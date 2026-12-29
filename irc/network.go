package irc

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"botIAask/bookmarks"
	"botIAask/config"
	"botIAask/internal/guard"
	"botIAask/logger"
	"botIAask/lurkquest"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

// ircNetwork owns one IRC server connection and its per-connection runtime state.
// It embeds *Bot so every global Bot method (getCfg, pfx, cmd, sanitize, IsAdmin, the
// DB handles, ...) is promoted for free; only connection-scoped behavior lives here.
type ircNetwork struct {
	*Bot
	name string

	conn *ircevent.Connection

	// pendingPings: in-flight CTCP PING round-trips keyed by folded nick (see ping_cmd.go).
	pingMu       sync.Mutex
	pendingPings map[string]pendingPing

	// statsMu guards connected/connectionTime (shadows nothing on Bot; Bot's own statsMu
	// guards the unrelated global aiRequests counter).
	statsMu        sync.Mutex
	connected      bool
	connectionTime time.Time

	// pace limits our outbound lines (see pacer.go); testSend, when set, captures them instead of using conn.
	pace     pacer
	testSend func(command, target, message string)

	// Channel membership tracking for this network: channel -> set of users.
	channelMembers map[string]map[string]struct{}
	membersMu      sync.RWMutex

	// sessionJoins: runtime-only JOINs on this network (not in config; lost on new
	// process, rejoined on IRC reconnect in-process).
	// !guard: casefolded channel -> stop channel of its join-limit loop (guard_cmd.go).
	guards  map[string]*guardRun
	guardMu sync.Mutex

	// Running channel games by folded channel (lurk_cmd.go).
	lurks   map[string]*lurkRun
	lurksMu sync.RWMutex

	sessionJoins   []config.IRChannel
	sessionJoinsMu sync.Mutex

	// NickServ notices (see nickserv.go)
	nsMu      sync.Mutex
	nsReplies []string
	nsSeq     int
	nsCapture bool

	authenticated bool
	authMu        sync.RWMutex

	// quit is closed by disconnectNetwork to cancel this network's initial-connect retry
	// loop (connectWithRetry) while it's still backing off and not yet live/registered in
	// b.networks — without this, removing/disabling an unreachable network during backoff
	// doesn't stop the retry, and it can re-register itself once the server comes back
	// despite being gone from config. quitOnce guards against a double close.
	quit     chan struct{}
	quitOnce sync.Once
}

// requestQuit closes n.quit exactly once (safe to call more than once or concurrently).
func (n *ircNetwork) requestQuit() {
	n.quitOnce.Do(func() { close(n.quit) })
}

// cancelled reports whether requestQuit has been called on this network.
func (n *ircNetwork) cancelled() bool {
	select {
	case <-n.quit:
		return true
	default:
		return false
	}
}

// netCfg reads this network's live config entry (fresh on every rehash).
func (b *ircNetwork) netCfg() config.IRCNetworkConfig {
	nc, _ := config.FindIRCNetworkByName(b.getCfg().IRC.Networks, b.name)
	return nc
}

// setBotMode sets or clears user mode +B on our own nick.
func (b *ircNetwork) setBotMode(on bool) {
	flag := "-B"
	if on {
		flag = "+B"
	}
	if err := b.conn.SendRaw("MODE " + b.conn.CurrentNick() + " " + flag); err != nil {
		log.Printf("irc[%s]: MODE %s: %v", b.name, flag, err)
	}
}

// disableBotMode saves bot_mode: false for this network and rehashes so every view of the
// config (web dashboard included) picks it up.
func (b *ircNetwork) disableBotMode() {
	clone, err := config.CloneConfig(b.getCfg())
	if err != nil {
		log.Printf("irc[%s]: disable bot_mode: %v", b.name, err)
		return
	}
	found := false
	for i := range clone.IRC.Networks {
		if strings.EqualFold(clone.IRC.Networks[i].Name, b.name) {
			clone.IRC.Networks[i].BotMode, found = false, true
		}
	}
	if !found {
		return
	}
	if err := config.SaveConfig(configPathOrDefault(b.Bot), clone); err != nil {
		log.Printf("irc[%s]: disable bot_mode: save config: %v", b.name, err)
		return
	}
	if err := b.RunRehash(fmt.Sprintf("irc[%s]: +B unsupported, bot_mode disabled", b.name)); err != nil {
		log.Printf("irc[%s]: disable bot_mode: rehash: %v", b.name, err)
	}
}

// isSelf reports whether nick is the bot's own nick on this connection.
func (b *ircNetwork) isSelf(nick string) bool {
	fold := bookmarks.IRCCaseFoldNick(nick)
	if fold == bookmarks.IRCCaseFoldNick(b.netCfg().Nickname) {
		return true
	}
	// The live nick can differ from the configured one (nick collision handling).
	return b.conn != nil && b.conn.CurrentNick() != "" && fold == bookmarks.IRCCaseFoldNick(b.conn.CurrentNick())
}

func (b *ircNetwork) isConnected() bool {
	b.statsMu.Lock()
	defer b.statsMu.Unlock()
	return b.connected
}

// IsAuthenticated returns whether this network is SASL-authenticated with
// services. Shadows the promoted Bot.IsAuthenticated (embedded via *Bot) —
// without this method, net.IsAuthenticated() resolves to Bot's method, which
// loops over networks calling net.IsAuthenticated() again: infinite recursion.
func (b *ircNetwork) IsAuthenticated() bool {
	b.authMu.RLock()
	defer b.authMu.RUnlock()
	return b.authenticated
}

// IsAdmin shadows the promoted Bot.IsAdmin: admin on this network means matching the
// global admin.admins list (bot-wide) OR this network's own admins list (network-only,
// config.IRCNetworkConfig.Admins).
func (b *ircNetwork) IsAdmin(fullHostmask string) bool {
	if b.Bot.IsAdmin(fullHostmask) {
		return true
	}
	for _, admin := range b.netCfg().Admins {
		if matchAdmin(fullHostmask, admin) {
			return true
		}
	}
	return false
}

// adminSessionKey builds the composite loggedInAdmins key so an admin session on one
// network doesn't leak admin rights on another (nicks aren't unique across networks).
func adminSessionKey(network, nick string) string {
	return network + "\x00" + bookmarks.IRCCaseFoldNick(nick)
}

// splitAdminSessionKey reverses adminSessionKey, returning the network name and the
// (already case-folded) nick.
func splitAdminSessionKey(key string) (network, foldedNick string, ok bool) {
	i := strings.IndexByte(key, 0)
	if i < 0 {
		return "", "", false
	}
	return key[:i], key[i+1:], true
}

// network looks up a live (connected or connecting) network by name.
func (b *Bot) network(name string) *ircNetwork {
	b.networksMu.RLock()
	defer b.networksMu.RUnlock()
	if n, ok := b.networks[name]; ok {
		return n
	}
	// Hand-typed "sekurnet:#chan" must still reach network "SekurNet".
	// ponytail: linear scan, a handful of networks at most.
	for k, n := range b.networks {
		if strings.EqualFold(k, name) {
			return n
		}
	}
	return nil
}

// networkOrDefault falls back to the first configured network when name is empty
// (back-compat for callers/rows that predate multi-network support).
func (b *Bot) networkOrDefault(name string) *ircNetwork {
	if name != "" {
		return b.network(name)
	}
	nets := b.getCfg().IRC.Networks
	if len(nets) == 0 {
		return nil
	}
	return b.network(nets[0].Name)
}

// networksSnapshot returns a stable slice of currently live networks.
func (b *Bot) networksSnapshot() []*ircNetwork {
	b.networksMu.RLock()
	defer b.networksMu.RUnlock()
	out := make([]*ircNetwork, 0, len(b.networks))
	for _, n := range b.networks {
		out = append(out, n)
	}
	return out
}

// NetworkStatus is a snapshot of one configured network's live connection state.
type NetworkStatus struct {
	Name          string `json:"name"`
	Server        string `json:"server"`
	Connected     bool   `json:"connected"`
	Authenticated bool   `json:"authenticated"`
	Nickname      string `json:"nickname"`
	ChannelCount  int    `json:"channel_count"`
	// AccountRegistration: server acknowledged IRCv3 draft/account-registration (REGISTER works).
	AccountRegistration bool `json:"account_registration"`
}

// NetworkStatuses returns one row per configured network (including any not yet
// connected), for the web dashboard.
func (b *Bot) NetworkStatuses() []NetworkStatus {
	cfgNets := b.getCfg().IRC.Networks
	out := make([]NetworkStatus, 0, len(cfgNets))
	for _, nc := range cfgNets {
		net := b.network(nc.Name)
		st := NetworkStatus{
			Name:         nc.Name,
			Server:       fmt.Sprintf("%s:%d", nc.Server, nc.Port),
			Nickname:     nc.Nickname,
			ChannelCount: len(nc.Channels),
		}
		if net != nil {
			st.Connected = net.isConnected()
			st.Authenticated = net.IsAuthenticated()
			if st.Connected {
				st.AccountRegistration = net.hasAccountReg()
			}
		}
		out = append(out, st)
	}
	return out
}

// Start launches one goroutine per configured network and blocks until all have
// exited. Each network's ircevent.Loop() handles its own reconnect-with-backoff
// internally once connected; the initial Connect() retries with capped backoff here.
func (b *Bot) Start() error {
	// Fire timed reminders and prime the pending-tell cache for the process lifetime.
	// Global (not per-network): reminders/tells are delivered on whichever network the
	// owner is currently seen on.
	b.startReminderScheduler()

	nets := b.getCfg().IRC.Networks
	var wg sync.WaitGroup
	for _, netCfg := range nets {
		if !netCfg.IsEnabled() {
			log.Printf("irc[%s]: enabled: false, skipping connect", netCfg.Name)
			continue
		}
		netCfg := netCfg
		wg.Add(1)
		guard.Go("irc:"+netCfg.Name, func() {
			defer wg.Done()
			b.runNetwork(netCfg)
		})
	}
	wg.Wait()
	return nil
}

// networkRestartDelay is how long runNetwork waits before rebuilding a network whose
// connection loop died unexpectedly (a var so tests can shorten it).
var networkRestartDelay = 30 * time.Second

// runLoop is ircevent's blocking event loop; a var only so tests can make it die.
var runLoop = (*ircevent.Connection).Loop

// runNetwork supervises one network for the process lifetime. ircevent's Loop() already
// reconnects forever after a disconnect, but if the loop ever ends without a quit request
// (a panic in the connect/loop path, or anything else that unwinds it), the network used to
// stay offline until the process was restarted. Now it is rebuilt from the current config
// and reconnected. Only an explicit quit (requestQuit: removal/disable, endpoint-change
// rehash, !quit, shutdown) stops it.
func (b *Bot) runNetwork(netCfg config.IRCNetworkConfig) {
	n := b.buildNetwork(netCfg)
	b.pendingMu.Lock()
	b.pending[netCfg.Name] = n
	b.pendingMu.Unlock()

	for b.runNetworkOnce(n) {
		log.Printf("irc[%s]: connection loop ended unexpectedly; restarting in %s", n.name, networkRestartDelay)
		select {
		case <-time.After(networkRestartDelay):
		case <-n.quit:
			b.dropPending(n)
			return
		}
		cur, ok := config.FindIRCNetworkByName(b.getCfg().IRC.Networks, n.name)
		if !ok || !cur.IsEnabled() {
			b.dropPending(n)
			return
		}
		n.stopGames()
		next := b.buildNetwork(cur)
		n.sessionJoinsMu.Lock()
		next.sessionJoins = append([]config.IRChannel(nil), n.sessionJoins...)
		n.sessionJoinsMu.Unlock()

		b.pendingMu.Lock()
		owned := b.pending[n.name] == n
		if owned {
			b.pending[n.name] = next
		}
		b.pendingMu.Unlock()
		if !owned { // removed or replaced while we were paused
			return
		}
		n = next
	}
}

// dropPending removes n from b.pending if it is still the registered instance.
func (b *Bot) dropPending(n *ircNetwork) {
	b.pendingMu.Lock()
	if b.pending[n.name] == n {
		delete(b.pending, n.name)
	}
	b.pendingMu.Unlock()
}

// runNetworkOnce connects n (retrying forever), promotes it from pending to live, and
// blocks in its event loop. It reports whether runNetwork should rebuild and reconnect:
// true only when the loop ended (or panicked) without a quit request and n still owns its
// name. In that case n is left registered in b.pending, so disconnectNetwork can still
// cancel it during the restart pause.
func (b *Bot) runNetworkOnce(n *ircNetwork) (restart bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic in irc[%s]: %v\n%s", n.name, r, debug.Stack())
			n.conn.Quit() // abandon this connection; its goroutines unwind on their own
			restart = !n.cancelled()
		}
		// Compare-and-delete: an endpoint-change rehash (ApplyLiveConfig) may have already
		// disconnected this instance and spawned its replacement under the same name, so
		// only touch entries that still point at n.
		b.networksMu.Lock()
		b.pendingMu.Lock()
		owned := b.networks[n.name] == n || b.pending[n.name] == n
		if b.networks[n.name] == n {
			delete(b.networks, n.name)
		}
		if restart && owned {
			b.pending[n.name] = n
		} else {
			restart = false
			if b.pending[n.name] == n {
				delete(b.pending, n.name)
			}
		}
		b.pendingMu.Unlock()
		b.networksMu.Unlock()
	}()

	if err := b.connectWithRetry(n); err != nil {
		if err == errNetworkCancelled {
			log.Printf("irc[%s]: connect cancelled (network removed/disabled while retrying)", n.name)
		} else {
			log.Printf("irc[%s]: connect failed permanently: %v", n.name, err)
		}
		return false
	}

	// Promote pending -> live atomically. If disconnectNetwork already took us out of
	// pending (removal/disable racing a just-completed connect), quit instead of going live.
	b.networksMu.Lock()
	b.pendingMu.Lock()
	owned := b.pending[n.name] == n && !n.cancelled()
	if b.pending[n.name] == n {
		delete(b.pending, n.name)
	}
	if owned {
		b.networks[n.name] = n
	}
	b.pendingMu.Unlock()
	b.networksMu.Unlock()
	if !owned {
		n.requestQuit()
		n.conn.QuitMessage = n.FormatQuitMessage("")
		n.conn.Quit()
		return false
	}

	runLoop(n.conn) // blocks; ircevent reconnects internally and only returns after Quit()
	return !n.cancelled()
}

// errNetworkCancelled is returned by connectWithRetry when n.quit is closed mid-backoff.
var errNetworkCancelled = errors.New("network connect cancelled")

// connectWithRetry retries n.conn.Connect() with capped exponential backoff (same retry
// policy the bot has always used for its single connection), stopping early if n.quit is
// closed. ircevent only enters its own reconnect path after Loop() runs; a failed first
// Connect() returns here and never reaches Loop(), so this is a daemon — retry forever
// rather than give up and leave idle.
func (b *Bot) connectWithRetry(n *ircNetwork) error {
	backoff := 2 * time.Second
	const maxBackoff = 2 * time.Minute
	for attempt := 1; ; attempt++ {
		if n.cancelled() {
			return errNetworkCancelled
		}
		if err := n.conn.Connect(); err == nil {
			return nil
		} else {
			log.Printf("irc[%s]: connect attempt %d failed (retrying in %s): %v", n.name, attempt, backoff, err)
		}
		select {
		case <-time.After(backoff):
		case <-n.quit:
			return errNetworkCancelled
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

// buildNetwork constructs one ircNetwork and registers its event callbacks, without
// connecting (see connectWithRetry). Callback bodies are the same as before multi-network
// support, scoped to this network via the *ircNetwork receiver.
func (b *Bot) buildNetwork(netCfg config.IRCNetworkConfig) *ircNetwork {
	n := &ircNetwork{Bot: b, name: netCfg.Name, channelMembers: make(map[string]map[string]struct{}), quit: make(chan struct{})}

	serverAddr := fmt.Sprintf("%s:%d", netCfg.Server, netCfg.Port)
	n.conn = &ircevent.Connection{
		Server:   serverAddr,
		Nick:     netCfg.Nickname,
		User:     netCfg.Nickname,
		RealName: netCfg.Nickname,
		UseTLS:   netCfg.UseSSL,
		Debug:    b.getCfg().Bot.Debug,
		RequestCaps: []string{"server-time", "message-tags", "sasl", capAccountReg, capAccountRegFinal,
			"extended-join", "account-notify", "account-tag", "chghost"}, // who is who: LurkQuest, !seen
		ReconnectFreq: 30 * time.Second,
		KeepAlive:     60 * time.Second,
		Timeout:       30 * time.Second,
		// Without this a line over 512 bytes is refused and never appears.
		AllowTruncation: true,
	}

	if netCfg.UseSSL && netCfg.TLSSkipVerify {
		n.conn.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in, e.g. bare-IP servers with no matching SANs
	}

	// Client certificate (CertFP): presented on every TLS connect when configured.
	if netCfg.UseSSL && netCfg.Services.ClientCert != "" {
		if pair, err := tls.X509KeyPair([]byte(netCfg.Services.ClientCert), []byte(netCfg.Services.ClientCert)); err != nil {
			log.Printf("[ERROR] irc[%s]: invalid client certificate: %v", n.name, err)
		} else {
			if n.conn.TLSConfig == nil {
				n.conn.TLSConfig = &tls.Config{}
			}
			n.conn.TLSConfig.Certificates = []tls.Certificate{pair}
		}
	}

	if netCfg.Services.Enabled && netCfg.Services.SASLExternal() {
		n.conn.UseSASL = true
		n.conn.SASLMech = "EXTERNAL"
	} else if netCfg.Services.Enabled {
		n.conn.SASLLogin = netCfg.Services.Username
		n.conn.SASLPassword = netCfg.Services.Password
		if b.getCfg().Bot.Debug {
			log.Printf("[DEBUG] irc[%s]: SASL Authentication enabled for user: %s", n.name, n.conn.SASLLogin)
		}
	}

	authSuccess := func(e ircmsg.Message) {
		n.authMu.Lock()
		n.authenticated = true
		n.authMu.Unlock()
		if b.getCfg().Bot.Debug {
			log.Printf("[DEBUG] irc[%s]: Successfully authenticated with services.", n.name)
		}
	}
	n.conn.AddCallback("900", authSuccess)
	n.conn.AddCallback("903", authSuccess)

	authFail := func(e ircmsg.Message) {
		n.authMu.Lock()
		n.authenticated = false
		n.authMu.Unlock()
		reason := ""
		if len(e.Params) > 0 {
			reason = e.Params[len(e.Params)-1]
		}
		log.Printf("[ERROR] irc[%s]: Authentication failed: %s", n.name, reason)
	}
	n.conn.AddCallback("902", authFail)
	n.conn.AddCallback("904", authFail)
	n.conn.AddCallback("905", authFail)

	// IRCv3 account-registration replies (REGISTER/VERIFY results and FAIL) feed the same
	// reply buffer as NickServ notices so the dashboard can show them.
	for _, cmd := range []string{"REGISTER", "VERIFY", "FAIL"} {
		n.conn.AddCallback(cmd, func(e ircmsg.Message) {
			if e.Command == "FAIL" && (len(e.Params) == 0 || (e.Params[0] != "REGISTER" && e.Params[0] != "VERIFY")) {
				return
			}
			n.recordNickServ(e.Command + " " + strings.Join(e.Params, " "))
		})
	}

	// ircevent has no wildcard callback: hook the error (4xx/5xx) and login (9xx) numerics.
	for c := 400; c <= 599; c++ {
		n.conn.AddCallback(strconv.Itoa(c), n.recordServerReply)
	}
	for c := 900; c <= 908; c++ {
		n.conn.AddCallback(strconv.Itoa(c), n.recordServerReply)
	}

	// 401 for NickServ = the network has no NickServ (services use SASL / account registration).
	n.conn.AddCallback("401", func(e ircmsg.Message) {
		if len(e.Params) >= 2 && strings.EqualFold(e.Params[1], "NickServ") {
			n.recordNickServ("This network has no NickServ (401 No such nick).")
		}
	})

	// Server verdict on our own user modes: MODE echo = accepted, 501 = unknown flag (no +B).
	n.conn.AddCallback("MODE", func(e ircmsg.Message) {
		if len(e.Params) >= 2 && strings.EqualFold(e.Params[0], n.conn.CurrentNick()) {
			if on, ok := botFlagChange(e.Params[1]); ok {
				log.Printf("irc[%s]: server accepted bot mode change (+B now %v)", n.name, on)
			}
		}
	})
	n.conn.AddCallback("501", func(e ircmsg.Message) {
		// +B is the only user mode the bot sets, so a 501 while bot_mode is on means the
		// network doesn't support it: turn it off for this network so reconnects stop retrying.
		if n.netCfg().BotMode {
			log.Printf("irc[%s]: server rejected user mode (501: %s); network doesn't support +B, disabling bot_mode for it", n.name, strings.Join(e.Params[min(1, len(e.Params)):], " "))
			guard.Go("irc:"+n.name+" disable bot_mode", n.disableBotMode) // off the read loop: rehash touches connections
		}
	})

	n.conn.AddConnectCallback(func(e ircmsg.Message) {
		log.Printf("irc[%s]: connected to %s! Joining channels...", n.name, serverAddr)
		n.statsMu.Lock()
		n.connectionTime = time.Now()
		n.connected = true
		n.statsMu.Unlock()
		if n.netCfg().BotMode {
			n.setBotMode(true)
		}
		n.syncGames("")
		// No SASL: identify with NickServ instead (password read live, never logged here).
		if svc := n.netCfg().Services; !svc.Enabled && svc.NickServPassword != "" {
			if err := n.conn.Privmsg("NickServ", "IDENTIFY "+svc.NickServPassword); err != nil {
				log.Printf("irc[%s]: NickServ identify: %v", n.name, err)
			}
		}
		for _, channel := range n.netCfg().Channels {
			if !channel.AutoJoinEnabled() {
				if b.getCfg().Bot.Debug {
					log.Printf("[DEBUG] irc[%s]: skipping auto-join (auto_join: false): %s", n.name, channel.Name)
				}
				continue
			}
			if b.getCfg().Bot.Debug {
				if channel.Password != "" {
					log.Printf("[DEBUG] irc[%s]: joining channel: %s (key set)", n.name, channel.Name)
				} else {
					log.Printf("[DEBUG] irc[%s]: joining channel: %s", n.name, channel.Name)
				}
			}
			if err := ircJoinWithKey(n.conn, channel); err != nil {
				log.Printf("irc[%s]: join %s: %v", n.name, channel.Name, err)
			}
		}
		n.rejoinSessionChannels()
	})

	n.conn.AddCallback("PRIVMSG", func(e ircmsg.Message) {
		if len(e.Params) < 2 { // malformed line from the server; indexing below would panic
			return
		}
		target := e.Params[0] // Channel or Nick
		message := e.Params[1]
		sender := e.Nick()

		// A pending "!gh add --private" token reply must never reach logs/, !seen, or
		// !tell — checked and consumed here, before any of that, rather than inside
		// dispatchCommand (which runs after the normal logging call below).
		if n.tryConsumePendingGitHubToken(target, message, sender) {
			return
		}

		if b.getCfg().Bot.Debug {
			log.Printf("[DEBUG] irc[%s]: PRIVMSG received - Sender: %s, Target: %s, Content: %s", n.name, sender, target, message)
		}

		if len(message) >= 2 && strings.HasPrefix(message, "\x01") && strings.HasSuffix(message, "\x01") {
			ctcpContent := message[1 : len(message)-1]
			if strings.HasPrefix(ctcpContent, "ACTION ") {
				actionMsg := ctcpContent[7:]
				logger.LogChannelEvent(n.name, target, logger.EventAction, sender, actionMsg, "")
				if b.tracker != nil {
					b.tracker.LogAction(n.name, sender)
				}
				ch, reply := seenTargets(target, sender)
				n.recordSeen(e, ch, "action", actionMsg)
				n.deliverTellsAsync(sender, reply)
				n.lurkSaid(target, sender, "* "+actionMsg)
			} else {
				n.handleCTCPRequest(sender, target, ctcpContent)
			}
		} else {
			logger.LogChannelEvent(n.name, target, logger.EventMessage, sender, message, "")
			if b.tracker != nil {
				b.tracker.LogMessage(n.name, sender)
			}
			ch, reply := seenTargets(target, sender)
			n.recordSeen(e, ch, "message", message)
			// In a PM, Params[0] is the bot's own nick: replies must go back to the sender.
			cmdTarget := target
			if !ircChannelTarget(target) {
				cmdTarget = sender
			}
			gameOnly := n.lurkSaid(target, sender, message)
			if !gameOnly {
				n.dispatchCommand(cmdTarget, message, sender, e.Source)
			}
			if !gameOnly && cmdTarget == target && !strings.HasPrefix(message, n.pfx()) && n.netCfg().YouTubePreviewOn(target) {
				n.announceYouTube(target, sender, message)
			}
			n.deliverTellsAsync(sender, reply)
		}
	})

	n.conn.AddCallback("NOTICE", func(e ircmsg.Message) {
		if len(e.Params) < 2 {
			return
		}
		target := e.Params[0]
		message := e.Params[1]
		sender := e.Nick()
		if n.handlePingReply(sender, message) {
			return
		}
		if strings.EqualFold(sender, "NickServ") {
			n.recordNickServ(message)
		} else {
			n.recordServerReply(e)
		}
		logger.LogChannelEvent(n.name, target, logger.EventNotice, sender, message, "")
		n.lurkSaid(target, sender, "* "+message)
	})

	n.conn.AddCallback("JOIN", func(e ircmsg.Message) {
		if len(e.Params) < 1 {
			return
		}
		target := e.Params[0] // Channel
		sender := e.Nick()
		logger.LogChannelEvent(n.name, target, logger.EventJoin, sender, "", "")

		n.membersMu.Lock()
		if _, exists := n.channelMembers[target]; !exists {
			n.channelMembers[target] = make(map[string]struct{})
		}
		n.channelMembers[target][sender] = struct{}{}
		n.membersMu.Unlock()

		if b.tracker != nil {
			b.tracker.LogJoin(n.name)
			n.refreshAdminsFor(sender)
		}

		n.recordSeen(e, target, "join", "")
		n.lurkJoined(e)
		if len(n.netCfg().Access) > 0 {
			src := e.Source
			guard.Go("channel access", func() { n.applyAccess(target, src) })
		}

		if b.bookmarksDB != nil && bookmarks.IRCCaseFoldNick(sender) != bookmarks.IRCCaseFoldNick(n.netCfg().Nickname) {
			// Off the read loop: a DB lookup plus several paced lines must not delay PING/PONG.
			guard.Go("join delivery", func() { n.deliverJoinReminders(sender, target) })
		}
	})

	n.conn.AddCallback("PART", func(e ircmsg.Message) {
		if len(e.Params) < 1 {
			return
		}
		target := e.Params[0] // Channel
		sender := e.Nick()
		message := ""
		if len(e.Params) > 1 {
			message = e.Params[1]
		}
		logger.LogChannelEvent(n.name, target, logger.EventPart, sender, message, "")

		n.membersMu.Lock()
		if members, exists := n.channelMembers[target]; exists {
			delete(members, sender)
		}
		if n.isSelf(sender) { // we left: nobody in that channel is tracked any more
			delete(n.channelMembers, target)
		}
		n.membersMu.Unlock()

		if b.tracker != nil {
			b.tracker.LogPart(n.name)
			n.refreshAdminsFor(sender)
		}

		n.recordSeen(e, target, "part", message)
		n.lurkLeft(target, sender, lurkquest.Part)
	})

	n.conn.AddCallback("KICK", func(e ircmsg.Message) {
		if len(e.Params) < 2 {
			return
		}
		target := e.Params[0] // Channel
		kicked := e.Params[1]
		sender := e.Nick()
		message := ""
		if len(e.Params) > 2 {
			message = e.Params[2]
		}
		logger.LogChannelEvent(n.name, target, logger.EventKick, sender, message, kicked)

		n.membersMu.Lock()
		if members, exists := n.channelMembers[target]; exists {
			delete(members, kicked)
		}
		if n.isSelf(kicked) {
			delete(n.channelMembers, target)
		}
		n.membersMu.Unlock()

		if b.tracker != nil {
			n.refreshAdminsFor(kicked)
		}
		n.lurkLeft(target, kicked, lurkquest.Kick)
	})

	// Channel MODE / TOPIC changes are logged so the rollup (web Channel Stats) can count them.
	n.conn.AddCallback("MODE", func(e ircmsg.Message) {
		if len(e.Params) < 2 || !ircChannelTarget(e.Params[0]) {
			return
		}
		logger.LogChannelEvent(n.name, e.Params[0], logger.EventMode, e.Nick(), strings.Join(e.Params[1:], " "), "")
		if strings.HasPrefix(e.Params[1], "+") && strings.Contains(e.Params[1], "o") && slices.ContainsFunc(e.Params[2:], n.isSelf) {
			n.lurkOps(e.Params[0], true)
		}
		n.lurkModes(e.Params[0])
	})
	n.conn.AddCallback("TOPIC", func(e ircmsg.Message) {
		if len(e.Params) < 2 || !ircChannelTarget(e.Params[0]) {
			return
		}
		logger.LogChannelEvent(n.name, e.Params[0], logger.EventTopic, e.Nick(), e.Params[1], "")
		n.lurkTopic(e.Params[0], e.Nick(), e.Params[1])
	})
	// 332 RPL_TOPIC: the topic found when joining.
	n.conn.AddCallback("332", func(e ircmsg.Message) {
		if len(e.Params) >= 3 {
			n.lurkTopic(e.Params[1], "", e.Params[2])
		}
	})

	// 353 RPL_NAMREPLY: who was already in a channel when we joined (JOIN only shows later arrivals).
	n.conn.AddCallback("353", func(e ircmsg.Message) {
		if len(e.Params) >= 4 {
			n.addNames(e.Params[2], e.Params[3])
		}
	})

	// 366 RPL_ENDOFNAMES: joined with a full member list; (re)apply a configured flood guard.
	n.conn.AddCallback("366", func(e ircmsg.Message) {
		if len(e.Params) >= 2 {
			n.syncGuards(e.Params[1])
			n.syncGames(e.Params[1])
		}
	})

	// Who is who in a game channel: 352 RPL_WHOREPLY (no login), 354 RPL_WHOSPCRPL (WHOX, login "0"
	// = none), and the changes the server announces.
	n.conn.AddCallback("352", func(e ircmsg.Message) {
		if len(e.Params) >= 6 {
			n.lurkKnown(e.Params[1], lurkquest.Who{Nick: e.Params[5], User: e.Params[2], Host: e.Params[3]})
		}
	})
	n.conn.AddCallback("354", func(e ircmsg.Message) {
		if len(e.Params) >= 7 && e.Params[1] == lurkWhoToken {
			who := lurkquest.Who{Nick: e.Params[5], User: e.Params[3], Host: e.Params[4]}
			if e.Params[6] != "0" {
				who.Account = e.Params[6]
			}
			n.lurkKnown(e.Params[2], who)
		}
	})
	n.conn.AddCallback("ACCOUNT", func(e ircmsg.Message) {
		if len(e.Params) >= 1 {
			n.lurkKnown("", whoSent(e))
		}
	})
	n.conn.AddCallback("CHGHOST", func(e ircmsg.Message) {
		if len(e.Params) >= 2 {
			n.lurkKnown("", lurkquest.Who{Nick: e.Nick(), User: e.Params[0], Host: e.Params[1]})
		}
	})

	// 404 ERR_CANNOTSENDTOCHAN: a line to a channel was refused (+m without ops or voice, a ban).
	n.conn.AddCallback("404", func(e ircmsg.Message) {
		if len(e.Params) >= 2 {
			n.lurkMuted(e.Params[1])
		}
	})

	// 482 ERR_CHANOPRIVSNEEDED: a !topic/!kick/MODE the server refused because the bot isn't opped.
	n.conn.AddCallback("482", func(e ircmsg.Message) {
		log.Printf("irc[%s]: refused, not channel operator: %s", n.name, strings.Join(e.Params[min(1, len(e.Params)):], " "))
		if len(e.Params) >= 2 {
			n.lurkOps(e.Params[1], false)
		}
	})

	// QUIT and NICK are not channel-specific, we'll log them globally or skip.
	n.conn.AddCallback("QUIT", func(e ircmsg.Message) {
		sender := e.Nick()
		message := ""
		if len(e.Params) > 0 {
			message = e.Params[0]
		}
		for _, channel := range n.renameMember(sender, "") {
			logger.LogChannelEvent(n.name, channel, logger.EventQuit, sender, message, "")
			n.lurkQuit(channel, sender, message)
		}

		// A quit ends the admin session: whoever takes the nick next must not inherit it
		// (admin notices, "logged-in admin" stats).
		b.loginsMu.Lock()
		quitKey := adminSessionKey(n.name, sender)
		wasAdmin := b.loggedInAdmins[quitKey]
		delete(b.loggedInAdmins, quitKey)
		b.loginsMu.Unlock()

		if b.tracker != nil {
			b.tracker.LogPart(n.name)
			if wasAdmin {
				n.updateTrackerAdmins()
			}
		}

		n.recordSeen(e, "", "quit", message)
	})

	n.conn.AddCallback("NICK", func(e ircmsg.Message) {
		if len(e.Params) < 1 {
			return
		}
		sender := e.Nick()
		newNick := e.Params[0]
		channels := n.renameMember(sender, newNick)
		if len(channels) > 0 && bookmarks.IRCCaseFoldNick(sender) != bookmarks.IRCCaseFoldNick(newNick) {
			n.recordSeen(e, channels[0], "nick", newNick)
		}
		for _, channel := range channels {
			logger.LogChannelEvent(n.name, channel, logger.EventNick, sender, newNick, "")
			n.lurkRenamed(channel, sender, newNick)
		}

		b.loginsMu.Lock()
		oldKey := adminSessionKey(n.name, sender)
		moved := b.loggedInAdmins[oldKey]
		if moved {
			delete(b.loggedInAdmins, oldKey)
			b.loggedInAdmins[adminSessionKey(n.name, newNick)] = true
		}
		b.loginsMu.Unlock()

		if b.tracker != nil && moved {
			n.updateTrackerAdmins()
		}
	})

	n.conn.AddDisconnectCallback(func(e ircmsg.Message) {
		n.statsMu.Lock()
		n.connected = false
		n.statsMu.Unlock()
		// Membership is rebuilt from JOIN/PART events after reconnecting; anyone who quit while we
		// were away would otherwise stay "present" (and "online" for reminders) forever.
		n.membersMu.Lock()
		n.channelMembers = make(map[string]map[string]struct{})
		n.membersMu.Unlock()
		n.gamesOffline()
		// Also clear authenticated: left true across a disconnect, it made
		// Bot.IsAuthenticated() (an OR across networks) report stale SASL success for a
		// network that's no longer even connected.
		n.authMu.Lock()
		n.authenticated = false
		n.authMu.Unlock()
		log.Printf("irc[%s]: disconnected from IRC server; reconnecting every %s until it succeeds", n.name, n.conn.ReconnectFreq)
	})

	return n
}

// ApplyLiveConfig swaps in a new config, then reconciles the live network set against
// newCfg.IRC.Networks: added networks are connected, removed ones are torn down,
// endpoint changes (server/port/nick/TLS/SASL) reconnect just that one network, and
// channel-list-only changes are hot join/part'd on the existing connection. No full
// bot restart is required for any network add/remove/edit.
func (b *Bot) ApplyLiveConfig(newCfg *config.Config) {
	oldCfg := b.cfg.Load()
	b.cfg.Store(newCfg)

	// Re-prime tellPending for the new network set: loadPendingTells only ever ran once
	// from Start(), so a network added at runtime (rather than present at process start)
	// started with an empty pending-tell cache and silently never delivered its
	// already-queued DB tells. Safe to call again — it only adds keys that DueReminders/
	// TakeTells' DB state still says are pending, never removes.
	b.loadPendingTells()

	b.rateLimiterMu.Lock()
	if newCfg.Bot.RateLimiting != nil && newCfg.Bot.RateLimiting.Enabled {
		w := time.Duration(newCfg.Bot.RateLimiting.Window) * time.Second
		b.rateLimiter = NewRateLimiter(w)
	} else {
		b.rateLimiter = nil
	}
	b.rateLimiterMu.Unlock()

	oldNames := config.IRCNetworkNames(enabledNetworks(oldCfg.IRC.Networks))
	newNames := config.IRCNetworkNames(enabledNetworks(newCfg.IRC.Networks))

	for _, name := range channelListDifference(oldNames, newNames) { // present in old, not new: removed
		b.disconnectNetwork(name)
	}
	for _, name := range channelListDifference(newNames, oldNames) { // present in new, not old: added
		netCfg, ok := config.FindIRCNetworkByName(newCfg.IRC.Networks, name)
		if !ok {
			continue
		}
		guard.Go("irc:"+name, func() { b.runNetwork(netCfg) })
	}
	for _, name := range stringsIntersect(oldNames, newNames) { // present in both
		oldN, ok1 := config.FindIRCNetworkByName(oldCfg.IRC.Networks, name)
		newN, ok2 := config.FindIRCNetworkByName(newCfg.IRC.Networks, name)
		if !ok1 || !ok2 {
			continue
		}
		if oldN.Server != newN.Server || oldN.Port != newN.Port || oldN.Nickname != newN.Nickname ||
			oldN.UseSSL != newN.UseSSL || oldN.TLSSkipVerify != newN.TLSSkipVerify || oldN.Services != newN.Services {
			b.disconnectNetwork(name)
			guard.Go("irc:"+name, func() { b.runNetwork(newN) })
			continue // reconnect already re-joins newN.Channels on connect; skip the hot diff below
		}
		net := b.network(name)
		if net == nil || !net.isConnected() {
			continue
		}
		if oldN.BotMode != newN.BotMode {
			net.setBotMode(newN.BotMode)
		}
		net.syncGuards("")
		net.syncGames("")
		oldAuto := config.IRChannelNamesAutoJoin(oldN.Channels)
		newAuto := config.IRChannelNamesAutoJoin(newN.Channels)
		for _, ch := range channelListDifference(oldAuto, newAuto) {
			_ = net.conn.Part(ch)
		}
		for _, chName := range channelListDifference(newAuto, oldAuto) {
			if entry, ok := config.FindIRChannelByName(newN.Channels, chName); ok {
				if err := ircJoinWithKey(net.conn, entry); err != nil {
					log.Printf("irc[%s]: rehash join %s: %v", name, chName, err)
				}
			}
		}
	}
	log.Printf("Bot configuration reloaded (networks synced).")
}

// disconnectNetwork quits and removes one network's connection; a no-op if not live.
func (b *Bot) disconnectNetwork(name string) {
	b.networksMu.Lock()
	net := b.networks[name]
	if net != nil {
		delete(b.networks, name)
	}
	b.networksMu.Unlock()

	// Also check pending: the network may still be backing off its initial connect and
	// never have reached b.networks. Without this, removing/disabling an unreachable
	// network is a no-op — its retry loop keeps running and re-registers itself once the
	// server comes back despite no longer being in config.
	b.pendingMu.Lock()
	pend := b.pending[name]
	if pend != nil {
		delete(b.pending, name)
	}
	b.pendingMu.Unlock()

	if net != nil {
		net.stopGames()
		net.requestQuit() // tells runNetwork's supervisor this exit is intentional
		net.conn.QuitMessage = net.FormatQuitMessage("")
		net.conn.Quit() // the goroutine blocked in runNetwork's conn.Loop() returns on its own
	}
	if pend != nil && pend != net {
		pend.requestQuit() // cancels connectWithRetry; runNetwork logs and returns
	}
}

// enabledNetworks filters out networks with enabled: false, for the add/remove diff in
// ApplyLiveConfig (disabling a network is treated the same as removing it; re-enabling,
// the same as adding it back).
func enabledNetworks(nets []config.IRCNetworkConfig) []config.IRCNetworkConfig {
	out := make([]config.IRCNetworkConfig, 0, len(nets))
	for _, n := range nets {
		if n.IsEnabled() {
			out = append(out, n)
		}
	}
	return out
}

func stringsIntersect(a, b []string) []string {
	setB := make(map[string]struct{}, len(b))
	for _, x := range b {
		setB[x] = struct{}{}
	}
	var out []string
	for _, x := range a {
		if _, ok := setB[x]; ok {
			out = append(out, x)
		}
	}
	return out
}

// RequestQuit sends QUIT to every connected network with FormatQuitMessage(override).
func (b *Bot) RequestQuit(override string) {
	for _, net := range b.networksSnapshot() {
		if !net.isConnected() {
			continue
		}
		net.requestQuit() // intentional: runNetwork must not reconnect after !quit/shutdown
		net.conn.QuitMessage = net.FormatQuitMessage(override)
		net.conn.Quit()
	}
}

// WaitDisconnected blocks until no network is connected any more, or timeout passes. Call it after
// RequestQuit so the QUIT lines are flushed before the process exits.
func (b *Bot) WaitDisconnected(timeout time.Duration) {
	for deadline := time.Now().Add(timeout); b.IsConnected() && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
}

// IsConnected returns true if the bot is connected to at least one IRC network.
func (b *Bot) IsConnected() bool {
	for _, net := range b.networksSnapshot() {
		if net.isConnected() {
			return true
		}
	}
	return false
}

// IsAuthenticated returns true if the bot is authenticated with services (SASL) on at
// least one network.
func (b *Bot) IsAuthenticated() bool {
	for _, net := range b.networksSnapshot() {
		if net.IsAuthenticated() {
			return true
		}
	}
	return false
}

// Broadcast sends a message to multiple channels. Each entry may be prefixed
// "networkName:#chan"; a bare "#chan" falls back to the first configured network
// (back-compat with single-network configs). Long text is split to fit IRC line limits.
func (b *Bot) Broadcast(channels []string, message string) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	defaultNet := ""
	if nets := b.getCfg().IRC.Networks; len(nets) > 0 {
		defaultNet = nets[0].Name
	}
	for _, raw := range channels {
		netName, chName := config.SplitNetworkChannel(raw, defaultNet)
		net := b.network(netName)
		if net == nil {
			log.Printf("broadcast: unknown network %q for channel %q", netName, chName)
			continue
		}
		net.broadcastOne(chName, msg)
	}
}

// broadcastOne sends message to one channel on this network, split to fit IRC line limits.
func (b *ircNetwork) broadcastOne(channel, msg string) {
	for _, chunk := range splitUTF8ByByteBudget(msg, ircTextBudget) {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		b.sendPrivmsg(channel, b.sanitize(chunk)) // paced by sendPrivmsg
	}
}

// SendMessage sends a message to a channel or user on the given network (used by the
// web server). An empty network falls back to the first configured network.
func (b *Bot) SendMessage(network, target, message string) {
	net := b.networkOrDefault(network)
	if net == nil {
		log.Printf("SendMessage: no live network %q (target %q)", network, target)
		return
	}
	net.sendPrivmsg(target, message)
}

// JoinChannelSession joins a channel on the given network for this process only (not
// persisted to config). Rejoined on IRC reconnect in-process.
func (b *Bot) JoinChannelSession(network string, entry config.IRChannel) error {
	net := b.networkOrDefault(network)
	if net == nil {
		return fmt.Errorf("unknown network %q", network)
	}
	return net.joinChannelSession(entry)
}

// PartChannelSession parts a session-only join on the given network and forgets it.
func (b *Bot) PartChannelSession(network, name string) error {
	net := b.networkOrDefault(network)
	if net == nil {
		return fmt.Errorf("unknown network %q", network)
	}
	return net.partChannelSession(name)
}

// ListSessionChannels returns session-only join entries for the given network (web admin).
func (b *Bot) ListSessionChannels(network string) []config.IRChannel {
	net := b.networkOrDefault(network)
	if net == nil {
		return nil
	}
	return net.listSessionChannels()
}

// NotifyAdmins sends a private message to every logged-in administrator, on whichever
// network they logged in on.
func (b *Bot) NotifyAdmins(message string) {
	b.loginsMu.RLock()
	keys := make([]string, 0, len(b.loggedInAdmins))
	for k := range b.loggedInAdmins {
		keys = append(keys, k)
	}
	b.loginsMu.RUnlock()
	for _, key := range keys {
		netName, nick, ok := splitAdminSessionKey(key)
		if !ok {
			continue
		}
		if net := b.network(netName); net != nil {
			net.sendPrivmsg(nick, message)
		}
	}
}

// NotifyLoggedInAdminsNotice sends a NOTICE to every admin in an active !admin session,
// on whichever network they logged in on.
func (b *Bot) NotifyLoggedInAdminsNotice(message string) {
	b.loginsMu.RLock()
	keys := make([]string, 0, len(b.loggedInAdmins))
	for k := range b.loggedInAdmins {
		keys = append(keys, k)
	}
	b.loginsMu.RUnlock()
	msg := b.sanitize(message)
	for _, key := range keys {
		netName, nick, ok := splitAdminSessionKey(key)
		if !ok {
			continue
		}
		net := b.network(netName)
		if net == nil || !net.isConnected() {
			continue
		}
		net.sendNotice(nick, msg)
	}
}

// NotifyLoggedInAdminsRehashSummary sends a header NOTICE plus one NOTICE per diff line,
// splitting long lines to stay under ircTextBudget.
func (b *Bot) NotifyLoggedInAdminsRehashSummary(source, timeRFC3339 string, diffLines []string) {
	if !b.IsConnected() {
		return
	}
	b.NotifyLoggedInAdminsNotice(fmt.Sprintf("Config rehash (%s) at %s", b.sanitize(source), timeRFC3339))
	for _, d := range diffLines {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		for _, chunk := range splitUTF8ByByteBudget(d, ircTextBudget) {
			if strings.TrimSpace(chunk) == "" {
				continue
			}
			b.NotifyLoggedInAdminsNotice(chunk)
		}
	}
}

// botFlagChange parses a user-mode string like "+iB" or "-B+w" and reports whether B was
// set (on=true) or cleared (on=false); ok is false when B is not mentioned.
func botFlagChange(modes string) (on, ok bool) {
	add := true
	for _, c := range modes {
		switch c {
		case '+':
			add = true
		case '-':
			add = false
		case 'B':
			on, ok = add, true
		}
	}
	return
}
