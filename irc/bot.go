package irc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"botIAask/ai"
	"botIAask/bookmarks"
	"botIAask/config"
	"botIAask/crypto"
	"botIAask/github"
	"botIAask/reddit"
	"botIAask/internal/guard"
	"botIAask/internal/ircusage"
	"botIAask/internal/sysinfo"
	"botIAask/logger"
	"botIAask/lurkquest"
	"botIAask/meta"
	"botIAask/progtodo"
	"botIAask/rss"
	"botIAask/stats"
	"botIAask/uploads"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircutils"
)

// Bot is the process-wide IRC manager: one Bot owns any number of network connections
// (see ircNetwork, irc/network.go) and everything genuinely global — the AI client, rate
// limiter, DB handles, and admin/ignore session state. Per-connection state (the actual
// *ircevent.Connection, channel membership, session joins) lives on ircNetwork instead.
type Bot struct {
	cfg       atomic.Pointer[config.Config]
	aiClient  *ai.Client
	startTime time.Time

	// networks holds one ircNetwork per configured/connected IRC network, keyed by
	// config.IRCNetworkConfig.Name. Populated by Start()/ApplyLiveConfig.
	networks   map[string]*ircNetwork
	networksMu sync.RWMutex

	// pending holds networks currently retrying their initial connect (connectWithRetry) —
	// constructed but not yet live/registered in networks. disconnectNetwork consults this
	// so removing/disabling a network still backing off actually cancels it (see
	// ircNetwork.quit) instead of leaking a goroutine that re-registers itself once the
	// server comes back despite no longer being in config.
	pending   map[string]*ircNetwork
	pendingMu sync.RWMutex

	// Rate limiting fields; swapped in ApplyLiveConfig under rateLimiterMu, read via limiter().
	rateLimiter   *RateLimiter
	rateLimiterMu sync.RWMutex

	// cmdSem bounds concurrent command handlers dispatched off the IRC read loop (see dispatchCommand).
	cmdSem chan struct{}

	// Version tracking
	version string

	// Admin and protection
	ignoreList map[string]bool
	ignoreMu   sync.RWMutex

	// Session management for admins. Keyed by adminSessionKey(network, nick) so an
	// admin session on one network doesn't grant admin rights on another.
	loggedInAdmins map[string]bool
	loginsMu       sync.RWMutex

	// Stats
	aiRequests int
	statsMu    sync.Mutex
	tracker    *stats.Tracker

	// Path for persisting config (e.g. announce_to_irc via !news start/stop)
	configPath string

	// RSS Database for !news
	rssDB *rss.Database

	// rssChannelsMu guards in-memory (non-persisted) mutation of cfg.RSS.Channels from
	// the !news on/off session toggle (RSS.Channels is process-global, not per-network).
	rssChannelsMu sync.Mutex

	// Bookmarks Database
	bookmarksDB *bookmarks.Database

	// Uploads Database
	uploadsDB *uploads.Database

	// Crypto Database
	cryptoDB *crypto.Database

	// Programmer TODO backlog
	progtodoDB *progtodo.Database

	// GitHub repo activity tracker, for !gh commands.
	githubFetcher *github.Fetcher

	// Subreddit announcer, for !reddit (and the dashboard via RedditFetcher).
	redditFetcher *reddit.Fetcher

	// pendingGHTokens tracks an in-flight "!gh add --private" PM token request, keyed like
	// adminSessionKey(network, nick). Guarded by ghTokenMu, not loginsMu — unrelated state.
	pendingGHTokens map[string]pendingGHTokenRequest
	ghTokenMu       sync.Mutex

	// Channel games (lurk_cmd.go): the store, and every game loaded so far. They live here and not
	// on ircNetwork so that a reconnect keeps them.
	gamesStore *lurkquest.Store
	games      map[gameKey]*lurkquest.Game
	gamesMu    sync.Mutex

	rehashHook   func(source string) error
	rehashHookMu sync.Mutex

	// tellPending: composite adminSessionKey(network, foldedNick) entries with waiting
	// !tell messages, so the per-line PRIVMSG path stays O(1) and only hits the DB when
	// something is due.
	tellPending map[string]struct{}
	tellMu      sync.RWMutex
}

// NewBot initializes a new Bot instance.
func NewBot(cfg *config.Config, aiClient *ai.Client) *Bot {
	bot := &Bot{
		aiClient:        aiClient,
		startTime:       time.Now(),
		networks:        make(map[string]*ircNetwork),
		pending:         make(map[string]*ircNetwork),
		version:         meta.Version,
		ignoreList:      make(map[string]bool),
		loggedInAdmins:  make(map[string]bool),
		tellPending:     make(map[string]struct{}),
		pendingGHTokens: make(map[string]pendingGHTokenRequest),
		cmdSem:          make(chan struct{}, 4),
	}
	bot.cfg.Store(cfg)

	// Initialize rate limiter
	if cfg.Bot.RateLimiting != nil && cfg.Bot.RateLimiting.Enabled {
		window := time.Duration(cfg.Bot.RateLimiting.Window) * time.Second
		bot.rateLimiter = NewRateLimiter(window)
	}

	return bot
}

// SetConfigPath sets the YAML path used when persisting config from IRC (e.g. !news start/stop).
func (b *Bot) SetConfigPath(path string) {
	b.configPath = path
}

// SetRSSDatabase sets the RSS database for the bot
func (b *Bot) SetRSSDatabase(db *rss.Database) {
	b.rssDB = db
}

// persistAnnounceToIRC updates rss.announce_to_irc and writes config to disk. The RSS fetcher reads the same cfg pointer, so the next broadcast in an in-flight Fetch() respects the new value.
func (b *Bot) persistAnnounceToIRC(enabled bool) error {
	v := enabled
	b.getCfg().RSS.AnnounceToIRC = &v
	path := b.configPath
	if path == "" {
		path = config.DefaultConfigPath
	}
	return config.SaveConfig(path, b.getCfg())
}

// SetBookmarksDatabase sets the bookmarks database for the bot
func (b *Bot) SetBookmarksDatabase(db *bookmarks.Database) {
	b.bookmarksDB = db
}

// SetStatsTracker sets the stats tracker for the bot
func (b *Bot) SetStatsTracker(t *stats.Tracker) {
	b.tracker = t
}

// SetUploadsDatabase sets the uploads database for the bot
func (b *Bot) SetUploadsDatabase(db *uploads.Database) {
	b.uploadsDB = db
}

// SetCryptoDatabase sets the crypto database for the bot
func (b *Bot) SetCryptoDatabase(db *crypto.Database) {
	b.cryptoDB = db
}

// SetProgtodoDatabase sets the programmer TODO / backlog database (IRC + web).
func (b *Bot) SetProgtodoDatabase(db *progtodo.Database) {
	b.progtodoDB = db
}

// SetRehashHook registers the process-wide live reload handler (set from main).
func (b *Bot) SetRehashHook(fn func(source string) error) {
	b.rehashHookMu.Lock()
	b.rehashHook = fn
	b.rehashHookMu.Unlock()
}

// RunRehash invokes the live reload handler (IRC admin, web, or SIGHUP).
func (b *Bot) RunRehash(source string) error {
	b.rehashHookMu.Lock()
	fn := b.rehashHook
	b.rehashHookMu.Unlock()
	if fn == nil {
		return fmt.Errorf("rehash is not configured")
	}
	return fn(source)
}

func configPathOrDefault(b *Bot) string {
	if b.configPath != "" {
		return b.configPath
	}
	return config.DefaultConfigPath
}

// Per-nick caps and list lengths: stop one user from filling the databases, and keep a single
// reply short enough that it cannot flood the bot off the server.
const (
	maxTodosPerNick     = 25
	maxRemindersPerNick = 25
	maxListLines        = 10
	maxOpenUploadLinks  = 3
)

func ircChannelTarget(s string) bool {
	return len(s) > 0 && (s[0] == '#' || s[0] == '&')
}

// parseJoinChannelAndKey parses text after "!join ": first word is #channel, remainder (if any) is the channel key.
func parseJoinChannelAndKey(rest string) (name, key string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", ""
	}
	name = fields[0]
	if !ircChannelTarget(name) {
		return "", ""
	}
	if len(fields) > 1 {
		key = strings.Join(fields[1:], " ")
	}
	return name, key
}

func ircJoinWithKey(conn *ircevent.Connection, ch config.IRChannel) error {
	if ch.Password != "" {
		return conn.Send("JOIN", ch.Name, ch.Password)
	}
	return conn.Join(ch.Name)
}

func channelsNotInFold(list []string, ch string) bool {
	for _, x := range list {
		if strings.EqualFold(x, ch) {
			return false
		}
	}
	return true
}

func channelListDifference(a, b []string) []string {
	var out []string
	for _, x := range a {
		if channelsNotInFold(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func (b *Bot) persistIRCChannelsToDisk() error {
	return config.SaveConfig(configPathOrDefault(b), b.getCfg())
}

func boolPtrEqualIR(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (b *ircNetwork) addIRCChannelToConfig(entry config.IRChannel) error {
	nets := b.getCfg().IRC.Networks
	for ni := range nets {
		if !strings.EqualFold(nets[ni].Name, b.name) {
			continue
		}
		for i, existing := range nets[ni].Channels {
			if strings.EqualFold(existing.Name, entry.Name) {
				if existing.Password == entry.Password && boolPtrEqualIR(existing.AutoJoin, entry.AutoJoin) {
					return nil
				}
				updated := append([]config.IRChannel(nil), nets[ni].Channels...)
				updated[i] = entry
				nets[ni].Channels = updated
				return b.persistIRCChannelsToDisk()
			}
		}
		// ponytail: copy-on-write of the slice only; the Channels field assignment itself is
		// still unsynchronised with readers. Full fix = swap a cloned *Config atomically.
		nets[ni].Channels = append(append([]config.IRChannel(nil), nets[ni].Channels...), entry)
		return b.persistIRCChannelsToDisk()
	}
	return fmt.Errorf("unknown network %q", b.name)
}

func (b *ircNetwork) removeIRCChannelFromConfig(ch string) error {
	nets := b.getCfg().IRC.Networks
	for ni := range nets {
		if !strings.EqualFold(nets[ni].Name, b.name) {
			continue
		}
		// Fresh slice (not Channels[:0]): concurrent readers ranging the old backing array must
		// never see entries shifted under them.
		out := make([]config.IRChannel, 0, len(nets[ni].Channels))
		for _, existing := range nets[ni].Channels {
			if !strings.EqualFold(existing.Name, ch) {
				out = append(out, existing)
			}
		}
		nets[ni].Channels = out
		return b.persistIRCChannelsToDisk()
	}
	return fmt.Errorf("unknown network %q", b.name)
}

// GetUptime returns the human-readable uptime of the bot.
func (b *Bot) GetUptime() string {
	return formatDuration(time.Since(b.startTime))
}

// FormatQuitMessage builds the IRC QUIT trailing message. Non-empty override (e.g. from !quit text)
// is returned as-is. Otherwise, if irc.quit_message is set, placeholders are expanded; if unset,
// the default is "<app name> <version> Uptime: <uptime>".
func (b *ircNetwork) FormatQuitMessage(override string) string {
	o := strings.TrimSpace(override)
	if o != "" {
		return o
	}
	tmpl := strings.TrimSpace(b.netCfg().QuitMessage)
	if tmpl == "" {
		return fmt.Sprintf("%s %s Uptime: %s", meta.Name, meta.Version, b.GetUptime())
	}
	return b.expandQuitTemplate(tmpl)
}

func (b *ircNetwork) expandQuitTemplate(tmpl string) string {
	r := strings.NewReplacer(
		"{name}", meta.Name,
		"{version}", meta.Version,
		"{uptime}", b.GetUptime(),
		"{nickname}", b.netCfg().Nickname,
	)
	return r.Replace(tmpl)
}

// GetStartTime returns the time the bot was initialized.
func (b *Bot) GetStartTime() time.Time {
	return b.startTime
}

// GetAIRequestCount returns the total number of AI requests processed.
func (b *Bot) GetAIRequestCount() int {
	b.statsMu.Lock()
	defer b.statsMu.Unlock()
	return b.aiRequests
}

// GetConfig returns the live in-memory config (read-only; do not mutate).
// For a snapshot before rehash, use config.CloneConfig(b.GetConfig()).
func (b *Bot) GetConfig() *config.Config {
	return b.cfg.Load()
}

// UpdateConfig applies fn to a copy of the live config and swaps it in, without a rehash: for
// settings the dashboard saves and applies on its own.
func (b *Bot) UpdateConfig(fn func(cfg *config.Config)) error {
	next, err := config.CloneConfig(b.getCfg())
	if err != nil {
		return err
	}
	fn(next)
	b.cfg.Store(next)
	return nil
}

// getCfg is the internal-use alias for GetConfig, used at hot read sites.
func (b *Bot) getCfg() *config.Config {
	return b.cfg.Load()
}

// pfx returns the live command prefix (e.g. "!"). Reads the atomic cfg pointer, so it's safe from any goroutine.
func (b *Bot) pfx() string {
	return b.cfg.Load().Bot.CommandPrefix
}

// cmd returns the live command name (e.g. "ask").
func (b *Bot) cmd() string {
	return b.cfg.Load().Bot.CommandName
}

// limiter returns the current rate limiter (nil if disabled). Swapped in ApplyLiveConfig under rateLimiterMu.
func (b *Bot) limiter() *RateLimiter {
	b.rateLimiterMu.RLock()
	defer b.rateLimiterMu.RUnlock()
	return b.rateLimiter
}

// IsAdmin checks if a given hostmask or account matches the admin list.
func (b *Bot) IsAdmin(fullHostmask string) bool {
	for _, admin := range b.getCfg().Admin.Admins {
		if matchAdmin(fullHostmask, admin) {
			return true
		}
	}
	return false
}

// matchAdmin matches an admin entry against a nick!user@host source as an anchored,
// case-insensitive glob (* and ?, config.MaskMatch), so "*!*@vhost" works while
// "~eth@user/eth" still can't pass for "~eth@user/eth2". An entry without "!"
// (e.g. ~user@user/account) is compared to the user@host part.
func matchAdmin(source, entry string) bool {
	entry = strings.TrimSpace(entry)
	// No password behind !admin: entries without a real host ("nick!*@*", "*@*") never match.
	if !config.AdminMaskOK(entry) {
		return false
	}
	if !strings.Contains(entry, "!") {
		if i := strings.IndexByte(source, '!'); i >= 0 {
			source = source[i+1:]
		}
	}
	return config.MaskMatch(entry, source)
}

func (b *ircNetwork) rejoinSessionChannels() {
	b.sessionJoinsMu.Lock()
	chs := append([]config.IRChannel(nil), b.sessionJoins...)
	b.sessionJoinsMu.Unlock()
	if len(chs) == 0 {
		return
	}
	if !b.isConnected() {
		return
	}
	for _, ch := range chs {
		if err := ircJoinWithKey(b.conn, ch); err != nil {
			log.Printf("irc[%s]: session rejoin %s: %v", b.name, ch.Name, err)
		}
	}
}

// joinChannelSession joins a channel for this process only (not in config). Rejoined on IRC reconnect in-process.
func (b *ircNetwork) joinChannelSession(entry config.IRChannel) error {
	name := strings.TrimSpace(entry.Name)
	if !ircChannelTarget(name) {
		return fmt.Errorf("invalid channel name")
	}
	if _, ok := config.FindIRChannelByName(b.netCfg().Channels, name); ok {
		return fmt.Errorf("channel already in config; edit autoinjoin or remove from list")
	}
	b.sessionJoinsMu.Lock()
	for _, s := range b.sessionJoins {
		if strings.EqualFold(s.Name, name) {
			b.sessionJoinsMu.Unlock()
			return fmt.Errorf("already in session-join list")
		}
	}
	b.sessionJoinsMu.Unlock()
	if !b.isConnected() {
		return fmt.Errorf("not connected to IRC")
	}
	if err := ircJoinWithKey(b.conn, entry); err != nil {
		return err
	}
	b.sessionJoinsMu.Lock()
	b.sessionJoins = append(b.sessionJoins, entry)
	b.sessionJoinsMu.Unlock()
	return nil
}

// partChannelSession parts a session-only join and forgets it.
func (b *ircNetwork) partChannelSession(name string) error {
	b.sessionJoinsMu.Lock()
	var out []config.IRChannel
	var partName string
	for _, s := range b.sessionJoins {
		if strings.EqualFold(s.Name, name) {
			partName = s.Name
			continue
		}
		out = append(out, s)
	}
	if partName == "" {
		b.sessionJoinsMu.Unlock()
		return fmt.Errorf("not a session-only join")
	}
	b.sessionJoins = out
	b.sessionJoinsMu.Unlock()
	if b.isConnected() {
		_ = b.conn.Part(partName)
	}
	return nil
}

// listSessionChannels returns session-only join entries (for web admin).
func (b *ircNetwork) listSessionChannels() []config.IRChannel {
	b.sessionJoinsMu.Lock()
	defer b.sessionJoinsMu.Unlock()
	return append([]config.IRChannel(nil), b.sessionJoins...)
}

// adminBurstFactor: senders with an active !admin session get this many times the burst.
const adminBurstFactor = 5

// rateLimited applies the per-sender limiter (when enabled) and tells the sender on refusal.
// The budget is per network+sender (target "" ), so hopping channels/PMs doesn't reset it.
func (b *ircNetwork) rateLimited(target, sender string) bool {
	rl, cfg := b.limiter(), b.getCfg().Bot.RateLimiting
	if rl == nil || cfg == nil { // disabled (a rehash may have just turned it off)
		return false
	}
	burst := cfg.Burst
	b.loginsMu.RLock()
	if b.loggedInAdmins[adminSessionKey(b.name, sender)] {
		burst *= adminBurstFactor
	}
	b.loginsMu.RUnlock()
	if rl.Allow(b.name, sender, "", burst) {
		return false
	}
	b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Rate limit exceeded. Please wait before sending more commands.", sender)))
	return true
}

// dispatchCommand runs handleCommand off the ircevent read goroutine so a slow
// HTTP/AI-bound command can't stall PING/PONG and get the bot ping-timed-out.
// cmdSem bounds concurrency; the semaphore is acquired inside the goroutine so
// the read loop itself never blocks — a burst of commands just parks extra
// goroutines instead of stalling message processing.
func (b *ircNetwork) dispatchCommand(target, message, sender, source string) {
	if !strings.HasPrefix(message, b.pfx()) {
		return
	}
	// Take a slot before spawning: when all slots are busy the command is dropped silently
	// (a reply per flooded line would only amplify the flood) instead of parking an unbounded
	// goroutine per line.
	select {
	case b.cmdSem <- struct{}{}:
	default:
		log.Printf("irc[%s]: command from %s dropped: all %d command slots busy", b.name, sender, cap(b.cmdSem))
		return
	}
	guard.Go("handleCommand", func() {
		defer func() { <-b.cmdSem }()
		b.handleCommand(target, message, sender, source)
	})
}

// expandAlias turns "!w Boston" into "!weather Boston". Only whole words count, so !wiki is safe,
// and the configured name of the AI command wins.
func (b *ircNetwork) expandAlias(message string) string {
	word, rest, args := strings.Cut(message, " ")
	short, isCmd := strings.CutPrefix(word, b.pfx())
	full, ok := ircusage.Aliases[short]
	switch {
	case !isCmd || !ok || short == b.cmd():
		return message
	case args:
		return b.pfx() + full + " " + rest
	}
	return b.pfx() + full
}

// handleCommand checks for the commands and interacts with the AI client or management functions.
func (b *ircNetwork) handleCommand(target, message, sender, source string) {
	isAdmin := b.IsAdmin(source)
	message = b.expandAlias(message)

	b.loginsMu.RLock()
	isLoggedInAdmin := b.loggedInAdmins[adminSessionKey(b.name, sender)]
	b.loginsMu.RUnlock()

	// !help [command] — alphabetical command list, or usage + explanation for one command
	if message == b.pfx()+"help" || strings.HasPrefix(message, b.pfx()+"help ") {
		b.handleHelpCommand(target, sender, message, isAdmin, isLoggedInAdmin)
		return
	}

	// Session commands
	if strings.HasPrefix(message, b.pfx()+"admin") {
		parts := strings.Fields(message)
		if len(parts) > 1 && parts[1] == "off" {
			b.loginsMu.Lock()
			delete(b.loggedInAdmins, adminSessionKey(b.name, sender))
			b.loginsMu.Unlock()
			if b.tracker != nil {
				b.updateTrackerAdmins()
			}
			b.sendPrivmsg(target, fmt.Sprintf("%s logged out of admin session.", sender))
		} else {
			if isAdmin {
				if isLoggedInAdmin {
					b.sendNotice(sender, "You are already logged in to an admin session.")
					return
				}
				b.loginsMu.Lock()
				b.loggedInAdmins[adminSessionKey(b.name, sender)] = true
				recipients := make([]string, 0, len(b.loggedInAdmins))
				for key := range b.loggedInAdmins {
					if netName, nick, ok := splitAdminSessionKey(key); ok && netName == b.name {
						recipients = append(recipients, nick)
					}
				}
				b.loginsMu.Unlock()
				if b.tracker != nil {
					b.updateTrackerAdmins()
				}
				b.sendPrivmsg(target, fmt.Sprintf("%s logged in to admin session.", sender))
				b.notifyLoggedInAdminsPendingApprovals(recipients)
			} else {
				if b.tracker != nil {
					b.tracker.LogFailedAuth(b.name)
				}
				log.Printf("irc[%s]: !admin refused for %s (no admin entry matches)", b.name, source)
				b.sendPrivmsg(target, fmt.Sprintf("%s not authorized.", sender))
			}
		}
		return
	}

	// Admin commands
	if isAdmin && isLoggedInAdmin {
		if strings.HasPrefix(message, b.pfx()+"join ") {
			rest := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"join "))
			chName, chKey := parseJoinChannelAndKey(rest)
			if chName == "" {
				return
			}
			entry := config.IRChannel{Name: chName, Password: chKey}
			if err := ircJoinWithKey(b.conn, entry); err != nil {
				log.Printf("!join: %v", err)
			}
			if err := b.addIRCChannelToConfig(entry); err != nil {
				log.Printf("persist irc channels: %v", err)
				b.sendPrivmsg(target, fmt.Sprintf("Joined %s but failed to save config: %v", chName, err))
			}
			if b.tracker != nil {
				b.tracker.LogAdminCommand(b.name)
			}
			if chKey != "" {
				b.sendPrivmsg(target, fmt.Sprintf("Joining %s (channel key stored in config)...", chName))
			} else {
				b.sendPrivmsg(target, fmt.Sprintf("Joining %s...", chName))
			}
			return
		}
		if strings.HasPrefix(message, b.pfx()+"part") {
			parts := strings.Fields(message)
			channel := target
			if len(parts) > 1 {
				channel = parts[1]
			}
			_ = b.conn.Part(channel)
			if ircChannelTarget(channel) {
				if err := b.removeIRCChannelFromConfig(channel); err != nil {
					log.Printf("persist irc channels: %v", err)
					b.sendPrivmsg(target, fmt.Sprintf("Parted %s but failed to save config: %v", channel, err))
				}
			}
			if b.tracker != nil {
				b.tracker.LogAdminCommand(b.name)
			}
			return
		}
		if message == b.pfx()+"rehash" {
			if err := b.RunRehash(sender); err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("Rehash failed: %v", err))
			} else {
				b.sendPrivmsg(target, "Config reloaded from disk.")
			}
			if b.tracker != nil {
				b.tracker.LogAdminCommand(b.name)
			}
			return
		}
		if strings.HasPrefix(message, b.pfx()+"ignore ") {
			user := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"ignore "))
			if user != "" {
				b.ignoreMu.Lock()
				b.ignoreList[adminSessionKey(b.name, user)] = true
				b.ignoreMu.Unlock()
				if b.tracker != nil {
					b.tracker.LogAdminCommand(b.name)
				}
				b.sendPrivmsg(target, fmt.Sprintf("Now ignoring %s", user))
			}
			return
		}
		if strings.HasPrefix(message, b.pfx()+"unignore ") {
			user := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"unignore "))
			if user != "" {
				b.ignoreMu.Lock()
				key := adminSessionKey(b.name, user)
				_, wasIgnored := b.ignoreList[key]
				delete(b.ignoreList, key)
				b.ignoreMu.Unlock()
				if b.tracker != nil {
					b.tracker.LogAdminCommand(b.name)
				}
				if wasIgnored {
					b.sendPrivmsg(target, fmt.Sprintf("No longer ignoring %s", user))
				} else {
					b.sendPrivmsg(target, fmt.Sprintf("%s was not ignored", user))
				}
			}
			return
		}
		if strings.HasPrefix(message, b.pfx()+"stats") {
			if b.tracker != nil {
				b.tracker.LogAdminCommand(b.name)
			}
			b.sendAdminStats(target, sender)
			return
		}
		if strings.HasPrefix(message, b.pfx()+"say ") {
			parts := strings.SplitN(message, " ", 3)
			if len(parts) >= 3 {
				ch := parts[1]
				msg := parts[2]
				b.sendPrivmsg(ch, msg)
				if b.tracker != nil {
					b.tracker.LogAdminCommand(b.name)
				}
			}
			return
		}
		if strings.HasPrefix(message, b.pfx()+"quit") {
			reason := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"quit"))
			if b.tracker != nil {
				b.tracker.LogAdminCommand(b.name)
			}
			b.RequestQuit(reason)
			return
		}

		// !kick, and !akick / !aop / !avoice (channel access lists in config, applied on JOIN)
		if f := strings.Fields(message); len(f) > 0 && strings.HasPrefix(f[0], b.pfx()) {
			cmd := strings.TrimPrefix(f[0], b.pfx())
			if _, isAccess := accessCmds[cmd]; isAccess || cmd == "kick" || cmd == "topic" || cmd == "guard" || cmd == "youtube" || cmd == "reddit" || cmd == "game" {
				if b.tracker != nil {
					b.tracker.LogAdminCommand(b.name)
				}
				switch cmd {
				case "kick":
					b.handleKickCommand(target, sender, f[1:])
				case "topic":
					b.handleTopicCommand(target, f[1:])
				case "guard":
					b.handleGuardCommand(target, sender, f[1:])
				case "youtube":
					b.handleYouTubeCommand(target, f[1:])
				case "reddit":
					b.handleRedditCommand(target, sender, f[1:])
				case "game":
					b.handleGameCommand(target, f[1:])
				default:
					b.handleAccessCommand(target, sender, cmd, f[1:])
				}
				return
			}
		}

		// Operator and Voice management
		if strings.HasPrefix(target, "#") {
			parts := strings.Fields(message)
			if len(parts) > 0 {
				cmd := strings.ToLower(parts[0])
				targetNick := sender
				if len(parts) > 1 {
					targetNick = parts[1]
				}

				switch cmd {
				case b.pfx() + "op":
					b.chanop("MODE", target, "+o", targetNick)
					if b.tracker != nil {
						b.tracker.LogAdminCommand(b.name)
					}
					return
				case b.pfx() + "deop":
					b.chanop("MODE", target, "-o", targetNick)
					if b.tracker != nil {
						b.tracker.LogAdminCommand(b.name)
					}
					return
				case b.pfx() + "voice":
					b.chanop("MODE", target, "+v", targetNick)
					if b.tracker != nil {
						b.tracker.LogAdminCommand(b.name)
					}
					return
				case b.pfx() + "devoice":
					b.chanop("MODE", target, "-v", targetNick)
					if b.tracker != nil {
						b.tracker.LogAdminCommand(b.name)
					}
					return
				}
			}
		}
	} else if isAdmin {
		// Log failed attempts to use admin commands without session
		if strings.HasPrefix(message, b.pfx()) {
			adminCmds := []string{"join", "part", "ignore", "unignore", "stats", "say", "quit", "rehash", "op", "deop", "voice", "devoice", "kick", "topic", "guard", "youtube", "game", "akick", "aop", "avoice"}
			parts := strings.Fields(message)
			if len(parts) > 0 {
				cmd := strings.TrimPrefix(parts[0], b.pfx())
				for _, ac := range adminCmds {
					if cmd == ac {
						if b.tracker != nil {
							b.tracker.LogFailedAuth(b.name)
						}
						break
					}
				}
			}
		}
	}

	// Check if user is ignored (per-network: adminSessionKey(network, nick))
	b.ignoreMu.RLock()
	ignored := b.ignoreList[adminSessionKey(b.name, sender)]
	b.ignoreMu.RUnlock()
	if ignored {
		return
	}

	// Handle !uptime command
	if strings.HasPrefix(message, b.pfx()+"uptime") {
		appUptime := time.Since(b.startTime)
		b.statsMu.Lock()
		ct := b.connectionTime
		b.statsMu.Unlock()
		sessionUptime := time.Since(ct)

		appUptimeStr := formatDuration(appUptime)
		sessionUptimeStr := formatDuration(sessionUptime)

		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("Bot uptime: App=%s, Session=%s", appUptimeStr, sessionUptimeStr)))
		return
	}

	// Handle !time [city|country|zone] (world clock, one city per IANA time zone; or the time in one place or zone)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"time" {
		if len(f) == 1 {
			b.handleTimeCommand(target)
			return
		}
		if b.rateLimited(target, sender) {
			return
		}
		b.handleTimePlaceCommand(target, sender, strings.Join(f[1:], " "))
		return
	}

	// Handle !lurk (LurkQuest, the idle RPG of channels where an admin switched it on)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"lurk" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleLurkCommand(target, sender, f[1:])
		return
	}

	// Handle !temp <value>C|F (Celsius <-> Fahrenheit)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"temp" {
		out, err := convertTemp(strings.Join(f[1:], ""))
		if err != nil {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: Usage: %stemp <value>C|F, e.g. %stemp 100C or %stemp 212F", sender, b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.sendPrivmsg(target, fmt.Sprintf("@%s: %s", sender, out))
		return
	}

	// Handle !bc command (Calculator)
	if strings.HasPrefix(message, b.pfx()+"bc ") {
		exprStr := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"bc "))
		if exprStr == "" {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sbc <expression>, e.g., %sbc 5+5", b.pfx(), b.pfx()))
			return
		}

		result, err := EvaluateExpression(exprStr)
		if err != nil {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: Error: %v", sender, err))
			return
		}

		b.sendPrivmsg(target, fmt.Sprintf("@%s: %s = %s", sender, exprStr, result))
		return
	}

	// Handle !ping <host> (single probe; rate-limited when enabled)
	{
		parts := strings.Fields(message)
		if len(parts) > 0 && parts[0] == b.pfx()+"ping" {
			if b.rateLimited(target, sender) {
				return
			}
			if len(parts) < 2 {
				b.startCTCPPing(target, sender)
				return
			}
			b.handlePingCommand(target, sender, parts[1])
			return
		}
	}

	// Handle !euro command (rate-limited: FetchRates hits a live, saturation-prone API)
	if strings.HasPrefix(message, b.pfx()+"euro") {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleEuroCommand(target)
		return
	}

	// Handle !peso command (rate-limited: see !euro)
	if strings.HasPrefix(message, b.pfx()+"peso") {
		if b.rateLimited(target, sender) {
			return
		}
		b.handlePesoCommand(target)
		return
	}

	// Handle !convert <amount> <from> <to> (rate-limited: see !euro)
	if strings.HasPrefix(message, b.pfx()+"convert") {
		if b.rateLimited(target, sender) {
			return
		}
		rest := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"convert"))
		b.handleConvertCommand(target, sender, rest)
		return
	}

	// Handle !crypto command
	if strings.HasPrefix(message, b.pfx()+"crypto") {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleCryptoCommand(target)
		return
	}

	// Handle !stock <name|ticker> [now|1d|3d|5d|1m|3m|6m|1y] (Yahoo Finance: stocks, ETFs, indices, crypto, forex)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"stock" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleStockCommand(target, sender, strings.Join(f[1:], " "))
		return
	}

	// Handle !flight <IATA> [YYYY-MM-DD] (AirLabs v9; api_key; date queries /schedules instead of live /flight)
	if strings.HasPrefix(message, b.pfx()+"flight") {
		if b.rateLimited(target, sender) {
			return
		}
		rest := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"flight"))
		if rest == "" {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sflight <IATA> [YYYY-MM-DD] — e.g. %sflight AA100", b.pfx(), b.pfx()))
			return
		}
		b.handleFlightCommand(target, sender, rest)
		return
	}

	// Handle !weather / !forecast [-f] <place> (Open-Meteo; comma in place is OK; -f = °F)
	if word, args, _ := strings.Cut(message, " "); word == b.pfx()+"weather" || word == b.pfx()+"forecast" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleWeatherArgs(target, sender, args, word == b.pfx()+"forecast")
		return
	}

	// Handle !ipcheck / !hostcheck <ip|host> (ipwho.is geolocation + ASN)
	if f := strings.Fields(message); len(f) > 0 && (f[0] == b.pfx()+"ipcheck" || f[0] == b.pfx()+"hostcheck") {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sipcheck <ip> | %shostcheck <host> — e.g. %shostcheck nasa.gov", b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.handleIPCheckCommand(target, sender, f[1])
		return
	}

	// Handle !latest <project|owner/repo|URL> (GitHub, GitLab, Codeberg, SourceForge, Repology)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"latest" {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %slatest <name|owner/repo|URL> — e.g. %slatest nginx, %slatest neovim/neovim, %slatest sf:keepass", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.handleLatestCommand(target, sender, f[1])
		return
	}

	// Handle !apple: newest stable macOS/iOS/iPadOS/watchOS/tvOS/visionOS (Apple developer releases feed)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"apple" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleAppleCommand(target, sender)
		return
	}

	// Handle !linux: newest popular distro releases + kernel.org trees
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"linux" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleLinuxCommand(target, sender)
		return
	}

	// Handle !kernel: !linux narrowed to the kernel.org trees
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"kernel" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleKernelCommand(target, sender)
		return
	}

	// Handle !wiki [lang:]<query> (Wikipedia search, best article URL)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"wiki" {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %swiki [lang:]<query> — e.g. %swiki argentina, %swiki es:bitcoin", b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.handleWikiCommand(target, sender, strings.Join(f[1:], " "))
		return
	}

	// Handle !callsign <call> (HamQTH, callook.info for US)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"callsign" {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) != 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %scallsign <call> — e.g. %scallsign W1AW, %sqrz LU1AA", b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.handleCallsignCommand(target, sender, f[1])
		return
	}

	// Handle !map <place> (Nominatim geocode, Google Maps link)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"map" {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %smap <place> — e.g. %smap buenos aires, argentina", b.pfx(), b.pfx()))
			return
		}
		b.handleMapCommand(target, sender, strings.Join(f[1:], " "))
		return
	}

	// Handle !dict [lang:]<word> (Wiktionary definitions)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"dict" {
		if b.rateLimited(target, sender) {
			return
		}
		if len(f) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sdict [lang:]<word> — e.g. %sdict serendipity, %sdict es:casa, %sdict it:gatto", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
			return
		}
		b.handleDictCommand(target, sender, strings.Join(f[1:], " "))
		return
	}

	// Handle !movie <title> (OMDb)
	if strings.HasPrefix(message, b.pfx()+"movie") {
		if b.rateLimited(target, sender) {
			return
		}
		rest := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"movie"))
		b.handleMovieCommand(target, sender, rest)
		return
	}

	// Handle !titles (top world headlines; the answer is shared and cached for 30 minutes)
	if f := strings.Fields(message); len(f) > 0 && f[0] == b.pfx()+"titles" {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleTitlesCommand(target, sender)
		return
	}

	// Handle !news command
	if strings.HasPrefix(message, b.pfx()+"news") {
		parts := strings.Fields(message)

		// Persist rss.announce_to_irc (global IRC broadcast on/off)
		if len(parts) > 1 && (parts[1] == "start" || parts[1] == "stop") {
			if isAdmin && isLoggedInAdmin {
				enabled := parts[1] == "start"
				if err := b.persistAnnounceToIRC(enabled); err != nil {
					b.sendPrivmsg(target, fmt.Sprintf("Failed to save config: %v", err))
				} else if enabled {
					b.sendPrivmsg(target, "RSS posting to IRC: ON (saved to config; applies to upcoming fetches).")
				} else {
					b.sendPrivmsg(target, "RSS posting to IRC: OFF (saved to config; in-flight fetch stops announcing).")
				}
			} else {
				b.sendPrivmsg(target, "Not authorized or session expired.")
			}
			return
		}

		// In-memory news toggling. Keyed "<network>:<channel>" (config.JoinNetworkChannel)
		// so the same channel name on two networks doesn't collide, and so this matches
		// the web dashboard's RSS-announce toggle (web/server.go), which uses the same key
		// format. rssChannelsMu (not membersMu, a per-network lock) guards this because
		// RSS.Channels is a single slice shared by every network's goroutine.
		if len(parts) > 1 && (parts[1] == "on" || parts[1] == "off") {
			if isAdmin && isLoggedInAdmin {
				on := parts[1] == "on"
				b.rssChannelsMu.Lock()
				defaultNet := config.DefaultRSSNetwork(b.getCfg().IRC.Networks)
				b.getCfg().RSS.Channels = config.SetRSSChannelAnnounce(b.getCfg().RSS.Channels, b.name, target, on, defaultNet)
				b.rssChannelsMu.Unlock()
				if on {
					b.sendPrivmsg(target, fmt.Sprintf("News enabled for %s (current session only).", target))
				} else {
					b.sendPrivmsg(target, fmt.Sprintf("News disabled for %s (current session only).", target))
				}
			} else {
				b.sendPrivmsg(target, "Not authorized or session expired.")
			}
			return
		}

		// Check if news enabled for this channel
		b.rssChannelsMu.Lock()
		defaultNet := config.DefaultRSSNetwork(b.getCfg().IRC.Networks)
		isNewsChannel := config.RSSChannelContainsFold(b.getCfg().RSS.Channels, b.name, target, defaultNet)
		b.rssChannelsMu.Unlock()

		if !isNewsChannel && !(isAdmin && isLoggedInAdmin) {
			return
		}

		if b.rateLimited(target, sender) {
			return
		}
		if b.rssDB == nil {
			b.sendPrivmsg(target, "RSS database not initialized.")
			return
		}

		limit := 5
		if len(parts) > 1 {
			if l, err := fmt.Sscanf(parts[1], "%d", &limit); err == nil && l > 0 {
				if limit > 10 {
					limit = 10
				}
			}
		}

		entries, err := b.rssDB.GetLastNews(limit)
		if err != nil {
			b.sendPrivmsg(target, fmt.Sprintf("Error fetching news: %v", err))
			return
		}

		if len(entries) == 0 {
			b.sendPrivmsg(target, "No news items found.")
			return
		}

		for _, e := range entries {
			displayLink := e.ShortLink
			if displayLink == "" && e.Link != "" {
				displayLink = rss.ShortenURL(e.Link)
			}

			b.sendPrivmsg(target, b.sanitize(rss.FormatIRCNewsLine(e, displayLink)))
		}
		return
	}

	// Handle !bookmark command
	if strings.HasPrefix(message, b.pfx()+"bookmark") {
		if b.bookmarksDB == nil {
			b.sendPrivmsg(target, "Bookmarks database not initialized.")
			return
		}

		body := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"bookmark"))
		if body == "" {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sbookmark ADD <URL> [nickname] | %sbookmark FIND <text>", b.pfx(), b.pfx()))
			return
		}
		firstSpace := strings.IndexByte(body, ' ')
		var sub, rest string
		if firstSpace < 0 {
			sub = strings.ToUpper(body)
			rest = ""
		} else {
			sub = strings.ToUpper(strings.TrimSpace(body[:firstSpace]))
			rest = strings.TrimSpace(body[firstSpace:])
		}

		switch sub {
		case "ADD":
			parts := strings.Fields(rest)
			if len(parts) < 1 {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sbookmark ADD <URL> [nickname]", b.pfx()))
				return
			}
			urlStr := parts[0]
			nickname := sender
			if len(parts) >= 2 {
				nickname = parts[1]
			}
			if !bookmarks.ValidBookmarkURL(urlStr) {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Invalid URL. Use http:// or https:// with a host (encode spaces in the URL).", sender))
				return
			}
			if !isAdmin {
				tenMinutesAgo := time.Now().Add(-10 * time.Minute)
				count, err := b.bookmarksDB.CountUserBookmarksSince(b.name, sender, tenMinutesAgo)
				if err != nil {
					log.Printf("Error checking bookmark rate limit: %v", err)
				} else if count >= 3 {
					b.sendPrivmsg(target, fmt.Sprintf("@%s: Rate limit reached. You can only add 3 bookmarks every 10 minutes.", sender))
					return
				}
			}
			hostname := "unknown"
			if idx := strings.Index(source, "@"); idx != -1 {
				hostname = source[idx+1:]
			}
			id, err := b.bookmarksDB.AddBookmark(b.name, urlStr, nickname, hostname)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE constraint failed") {
					b.sendPrivmsg(target, fmt.Sprintf("@%s: URL already bookmarked.", sender))
				} else {
					b.sendPrivmsg(target, fmt.Sprintf("@%s: Error adding bookmark: %v", sender, err))
				}
				return
			}
			prefix := "\x0303,01[BOOKMARK]\x03"
			b.sendPrivmsg(target, fmt.Sprintf("%s @%s: Bookmark added successfully! (ID: %d)", prefix, sender, id))

		case "FIND":
			if strings.TrimSpace(rest) == "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sbookmark FIND <text>", b.pfx()))
				return
			}
			list, err := b.bookmarksDB.FindBookmarksByURLContains(b.name, strings.TrimSpace(rest), 10)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error searching bookmarks: %v", sender, err))
				return
			}
			if len(list) == 0 {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: No bookmarks matched that URL pattern.", sender))
				return
			}
			pairs := make([]string, 0, len(list))
			for _, bm := range list {
				pairs = append(pairs, fmt.Sprintf("#%d %s", bm.ID, bm.URL))
			}
			out := strings.Join(pairs, " | ")
			b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: %s", sender, out)))

		default:
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sbookmark ADD <URL> [nickname] | %sbookmark FIND <text>", b.pfx(), b.pfx()))
		}
		return
	}

	if strings.HasPrefix(message, b.pfx()+"reminder") {
		if b.bookmarksDB == nil {
			b.sendPrivmsg(target, "Bookmarks database not initialized.")
			return
		}
		body := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"reminder"))
		if body == "" {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder add <note> | %sreminder del <id> | %sreminder list | %sreminder read <id>", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
			return
		}
		firstSpace := strings.IndexByte(body, ' ')
		var sub, rest string
		if firstSpace < 0 {
			sub = body
			rest = ""
		} else {
			sub = strings.TrimSpace(body[:firstSpace])
			rest = strings.TrimSpace(body[firstSpace:])
		}
		switch strings.ToLower(sub) {
		case "add":
			if rest == "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder add <time> <note> — time e.g. 30m, 2h, 3d, or 0 to deliver on next join", b.pfx()))
				return
			}
			// Optional leading time token: "0" or no-duration => legacy on-join delivery;
			// a positive duration schedules one-shot delivery at that time.
			var dueAt *time.Time
			note := rest
			tokSpace := strings.IndexByte(rest, ' ')
			if tokSpace > 0 {
				if dur, ok := parseReminderDelay(rest[:tokSpace]); ok {
					note = strings.TrimSpace(rest[tokSpace+1:])
					if dur > 0 {
						due := time.Now().Add(dur)
						dueAt = &due
					}
				}
			}
			if note == "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder add <time> <note>", b.pfx()))
				return
			}
			if n, err := b.bookmarksDB.CountRemindersFor(b.name, sender); err == nil && n >= maxRemindersPerNick {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: You already have %d reminders; delete some with %sreminder del <id> first.", sender, n, b.pfx()))
				return
			}
			id, err := b.bookmarksDB.AddReminder(b.name, sender, note, dueAt)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error adding reminder: %v", sender, err))
				return
			}
			if dueAt != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Reminder added (id %s), due in %s.", sender, id, humanizeDuration(time.Until(*dueAt))))
			} else {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Reminder added (id %s); I'll deliver it when you next join.", sender, id))
			}
		case "del":
			fields := strings.Fields(rest)
			if len(fields) < 1 {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder del <id>", b.pfx()))
				return
			}
			pid := fields[0]
			ok, err := b.bookmarksDB.DeleteReminder(b.name, sender, pid)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error deleting reminder: %v", sender, err))
				return
			}
			if !ok {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: No reminder with that id, or not yours.", sender))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("@%s: Reminder %s deleted.", sender, pid))
		case "list":
			if rest != "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder list", b.pfx()))
				return
			}
			rems, err := b.bookmarksDB.ListReminders(b.name, sender)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error listing reminders: %v", sender, err))
				return
			}
			if len(rems) == 0 {
				return
			}
			const maxListNoteBytes = 120
			extra := max(len(rems)-maxListLines, 0)
			rems = rems[:len(rems)-extra]
			for _, r := range rems {
				note := truncateReminderNotice(r.Note, maxListNoteBytes)
				when := "on next join"
				if r.DueAt != nil {
					when = "due in " + humanizeDuration(time.Until(*r.DueAt))
				}
				// NOTICE to the owner only: reminder text must not be printed into the channel.
				b.sendNotice(sender, fmt.Sprintf("[%s] (%s) %s", r.PublicID, when, note))
			}
			if extra > 0 {
				b.sendNotice(sender, fmt.Sprintf("(+%d more; %sreminder read <id> shows one)", extra, b.pfx()))
			}
		case "read":
			fields := strings.Fields(rest)
			if len(fields) < 1 {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder read <id>", b.pfx()))
				return
			}
			pid := fields[0]
			r, ok, err := b.bookmarksDB.GetReminder(b.name, sender, pid)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error reading reminder: %v", sender, err))
				return
			}
			if !ok {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: No reminder with that id, or not yours.", sender))
				return
			}
			b.sendNotice(sender, fmt.Sprintf("[%s] %s", r.PublicID, truncateReminderNotice(r.Note, 400)))
		default:
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sreminder add <time> <note> | %sreminder del <id> | %sreminder list | %sreminder read <id>", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
		}
		return
	}

	// !tell <nick> <message> — deliver a message when that nick is next seen
	if strings.HasPrefix(message, b.pfx()+"tell") {
		b.handleTellCommand(target, sender, message)
		return
	}

	// !chanstats [#chan] [days] — busiest hours / top talkers from the channel logs
	if message == b.pfx()+"chanstats" || strings.HasPrefix(message, b.pfx()+"chanstats ") {
		if b.rateLimited(target, sender) {
			return
		}
		b.handleChanStatsCommand(target, sender, message, isAdmin && isLoggedInAdmin)
		return
	}

	// !seen <nick> — report a nick's last observed activity
	if strings.HasPrefix(message, b.pfx()+"seen") {
		b.handleSeenCommand(target, sender, message)
		return
	}

	// !todo add | !todo private (admins) | !todo list | !todo del — per-user list/delete; add uses random id like pastes
	if strings.HasPrefix(message, b.pfx()+"todo") {
		if b.progtodoDB == nil {
			b.sendPrivmsg(target, "Programmer TODO system not initialized.")
			return
		}
		parts := strings.Fields(message)
		if len(parts) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo add <text> | %stodo private <text> (admins) | %stodo list | %stodo del <id>", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
			return
		}
		sub := strings.ToLower(parts[1])
		todoBodyAfterSub := func() string {
			skip := len(parts[0]) + 1 + len(parts[1])
			if skip >= len(message) {
				return ""
			}
			return strings.TrimSpace(message[skip:])
		}
		switch sub {
		case "add":
			body := todoBodyAfterSub()
			if body == "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo add <text>", b.pfx()))
				return
			}
			if n, err := b.progtodoDB.CountByAuthor(sender, b.name); err == nil && n >= maxTodosPerNick {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: You already have %d TODOs; delete some with %stodo del <id> first.", sender, n, b.pfx()))
				return
			}
			// Public backlog: visible to all web users (non–dashboard-staff see non–staff-only rows).
			id, err := b.progtodoDB.Add(body, sender, b.name, false, "")
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error saving TODO: %v", sender, err))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("@%s: TODO %s added. Visible on the web TODO list (use %stodo private for staff-only).", sender, id, b.pfx()))
		case "private", "staff":
			if !isAdmin {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Only config admins can add staff-only TODOs. Use %stodo add <text> for the public backlog.", sender, b.pfx()))
				return
			}
			body := todoBodyAfterSub()
			if body == "" {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo private <text>  (dashboard staff only; alias: %stodo staff <text>)", b.pfx(), b.pfx()))
				return
			}
			id, err := b.progtodoDB.Add(body, sender, b.name, true, "")
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error saving TODO: %v", sender, err))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("@%s: TODO %s added (visible to dashboard staff only).", sender, id))
		case "list":
			if len(parts) != 2 {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo list", b.pfx()))
				return
			}
			items, err := b.progtodoDB.ListByAuthor(sender, b.name)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error listing TODOs: %v", sender, err))
				return
			}
			if len(items) == 0 {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: You have no TODO entries.", sender))
				return
			}
			const maxTodoLine = 200
			extra := max(len(items)-maxListLines, 0)
			items = items[:len(items)-extra]
			for _, it := range items {
				note := it.Body
				if len(note) > maxTodoLine {
					note = note[:maxTodoLine-3] + "..."
				}
				line := fmt.Sprintf("@%s: [%s] %s", sender, it.ID, note)
				if it.AdminOnly {
					line += " (staff-only)"
				}
				b.sendPrivmsg(target, b.sanitize(line))
			}
			if extra > 0 {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: (+%d more, newest first; %stodo del <id> frees a slot)", sender, extra, b.pfx()))
			}
		case "del", "delete":
			if len(parts) < 3 {
				b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo del <id>", b.pfx()))
				return
			}
			pubID := parts[2]
			ok, err := b.progtodoDB.DeleteByAuthor(sender, b.name, pubID)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error deleting: %v", sender, err))
				return
			}
			if !ok {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: No TODO with that id, or it is not yours.", sender))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("@%s: TODO %s deleted.", sender, pubID))
		default:
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %stodo add <text> | %stodo private <text> (admins) | %stodo list | %stodo del <id>", b.pfx(), b.pfx(), b.pfx(), b.pfx()))
		}
		return
	}

	// Handle !spec command (Restored)
	if strings.HasPrefix(message, b.pfx()+"spec") {
		spec := "System Prompt: You are a helpful IRC bot. Keep responses concise and suitable for IRC."
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: %s", sender, spec)))
		return
	}

	// Ticket commands (Admin only)
	if strings.HasPrefix(message, b.pfx()+"ticket") {
		if !isAdmin || !isLoggedInAdmin {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: Authorized admins only.", sender))
			return
		}
		if b.uploadsDB == nil {
			b.sendPrivmsg(target, "Uploads system not initialized.")
			return
		}
		parts := strings.Fields(message)
		if len(parts) < 2 {
			b.sendPrivmsg(target, fmt.Sprintf("Usage: %sticket pending/approve/cancel [ID]", b.pfx()))
			return
		}
		cmd := parts[1]

		if cmd == "pending" {
			pending, err := b.uploadsDB.GetPendingTickets()
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("Error fetching pending tickets: %v", err))
				return
			}
			if len(pending) == 0 {
				b.sendPrivmsg(target, "No pending tickets.")
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("Found %d pending ticket(s):", len(pending)))
			const maxPendingLines = 15
			extra := max(len(pending)-maxPendingLines, 0)
			pending = pending[:len(pending)-extra]
			for _, t := range pending {
				expiryStr := "Never"
				if t.ExpiresInDays > 0 {
					expiryStr = fmt.Sprintf("%d days", t.ExpiresInDays)
				}
				elapsed := time.Since(t.CreatedAt).Round(time.Minute)
				kind := "paste"
				if t.IsFile() {
					kind = "file"
				}
				b.sendPrivmsg(target, fmt.Sprintf("- [%s] [%s] %s by %s (Requested: %s expiry, Submitted: %s ago)",
					t.TicketID, kind, t.Title, t.Username, expiryStr, elapsed))
			}
			if extra > 0 {
				b.sendPrivmsg(target, fmt.Sprintf("(+%d more: see the web dashboard)", extra))
			}
		} else if cmd == "approve" {
			if len(parts) < 3 {
				b.sendPrivmsg(target, "Usage: !ticket approve <ID>")
				return
			}
			ticketID := parts[2]
			err := b.uploadsDB.ApproveTicket(ticketID)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("Error approving ticket: %v", err))
				return
			}
			u, _ := b.uploadsDB.GetUploadByTicketID(ticketID)
			pubURL := fmt.Sprintf("%s/p/%s", b.getCfg().Web.BaseURL, ticketID)
			if u != nil && u.IsFile() {
				pubURL = fmt.Sprintf("%s/f/%s", b.getCfg().Web.BaseURL, ticketID)
			}
			b.sendPrivmsg(target, fmt.Sprintf("Ticket %s approved. View at: %s", ticketID, pubURL))
			// Also notify the requester's own channel/network — it may differ from the
			// approving admin's, and the web approval path already does this (server.go
			// handlePasteApprove/handleUploadApprove).
			if u != nil && (u.Network != b.name || u.Channel != target) {
				b.SendMessage(u.Network, u.Channel, fmt.Sprintf("\x0303[APPROVED]\x03 Ticket %s has been approved and published: %s", ticketID, pubURL))
			}
		} else if cmd == "cancel" {
			if len(parts) < 3 {
				b.sendPrivmsg(target, "Usage: !ticket cancel <ID>")
				return
			}
			ticketID := parts[2]
			u, _ := b.uploadsDB.GetUploadByTicketID(ticketID)
			err := b.uploadsDB.CancelTicket(ticketID)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("Error cancelling ticket: %v", err))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("Ticket %s cancelled.", ticketID))
			if u != nil && (u.Network != b.name || u.Channel != target) {
				b.SendMessage(u.Network, u.Channel, fmt.Sprintf("\x0304[REJECTED]\x03 Ticket %s was rejected by an administrator.", ticketID))
			}
		}
		return
	}

	// GitHub tracker admin commands
	if strings.HasPrefix(message, b.pfx()+"gh") {
		if !isAdmin || !isLoggedInAdmin {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: Authorized admins only.", sender))
			return
		}
		if b.githubFetcher == nil {
			b.sendPrivmsg(target, "GitHub tracker not initialized.")
			return
		}
		b.handleGHCommand(target, message, sender, source)
		return
	}

	// Paste command
	if strings.HasPrefix(message, b.pfx()+"paste") {
		if b.uploadsDB == nil {
			b.sendPrivmsg(target, "Pastes system not initialized.")
			return
		}
		if n, err := b.uploadsDB.CountOpenSessions(sender, b.name); err == nil && n >= maxOpenUploadLinks {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: You already have %d unused upload links; use one (they expire in 30m).", sender, n))
			return
		}
		token := generateToken(16)
		err := b.uploadsDB.CreateUploadSession(token, sender, target, b.name)
		if err != nil {
			b.sendPrivmsg(target, fmt.Sprintf("Error creating paste session: %v", err))
			return
		}
		uploadURL := fmt.Sprintf("%s/upload?token=%s", b.getCfg().Web.BaseURL, token)
		b.sendPrivmsg(sender, fmt.Sprintf("Paste requested. Fill the form here (expires in 30m): %s", uploadURL))
		b.sendPrivmsg(target, fmt.Sprintf("@%s: I've sent you a private message with the paste link.", sender))
		return
	}

	// File upload command
	if strings.HasPrefix(message, b.pfx()+"upload") {
		if b.uploadsDB == nil {
			b.sendPrivmsg(target, "Uploads system not initialized.")
			return
		}
		if n, err := b.uploadsDB.CountOpenSessions(sender, b.name); err == nil && n >= maxOpenUploadLinks {
			b.sendPrivmsg(target, fmt.Sprintf("@%s: You already have %d unused upload links; use one (they expire in 30m).", sender, n))
			return
		}
		token := generateToken(16)
		err := b.uploadsDB.CreateFileUploadSession(token, sender, target, b.name)
		if err != nil {
			b.sendPrivmsg(target, fmt.Sprintf("Error creating upload session: %v", err))
			return
		}
		uploadURL := fmt.Sprintf("%s/upload?token=%s", b.getCfg().Web.BaseURL, token)
		b.sendPrivmsg(sender, fmt.Sprintf("File upload requested. Upload here (expires in 30m): %s", uploadURL))
		b.sendPrivmsg(target, fmt.Sprintf("@%s: I've sent you a private message with the upload link.", sender))
		return
	}

	downloadCmd := b.pfx() + "download"
	if strings.HasPrefix(message, downloadCmd) {
		suf := strings.TrimPrefix(message, downloadCmd)
		if suf == "" || strings.HasPrefix(suf, " ") {
			if b.uploadsDB == nil {
				b.sendPrivmsg(target, "Uploads system not initialized.")
				return
			}
			const maxDownloadList = 10
			limit := maxDownloadList
			parts := strings.Fields(message)
			if len(parts) > 1 {
				n, err := strconv.Atoi(parts[1])
				if err != nil || n <= 0 {
					b.sendPrivmsg(target, fmt.Sprintf("Usage: %sdownload [N] — list your approved file uploads (newest first); N = last N files (max %d).", b.pfx(), maxDownloadList))
					return
				}
				if n > maxDownloadList {
					n = maxDownloadList
				}
				limit = n
			}
			files, err := b.uploadsDB.ListApprovedFilesByUser(sender, b.name, limit)
			if err != nil {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: Error listing uploads: %v", sender, err))
				return
			}
			if len(files) == 0 {
				b.sendPrivmsg(target, fmt.Sprintf("@%s: No approved file uploads found.", sender))
				return
			}
			b.sendPrivmsg(target, fmt.Sprintf("@%s: %d file(s) (newest first):", sender, len(files)))
			for _, u := range files {
				name := u.OriginalFilename
				if name == "" {
					name = u.Title
				}
				if name == "" {
					name = u.TicketID
				}
				url := fmt.Sprintf("%s/f/%s", b.getCfg().Web.BaseURL, u.TicketID)
				b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("  %s — %s", name, url)))
			}
			return
		}
	}

	// Handle !ask command
	if strings.HasPrefix(message, b.pfx()+b.cmd()) {
		// Check rate limiting if enabled
		if b.rateLimited(target, sender) {
			return
		}

		if b.getCfg().Bot.Debug {
			log.Printf("[DEBUG] Command detected - Target: %s, Question: %s, Sender: %s\n", target, message, sender)
		}

		question := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+b.cmd()))
		if question == "" {
			return
		}

		// Bound the AI request so a hung LM Studio can't hold this goroutine forever.
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		// Track request. b.aiRequests is a *Bot field; must lock Bot.statsMu explicitly
		// (b.statsMu here would resolve to ircNetwork.statsMu, an unrelated per-connection
		// mutex — see GetAIRequestCount/sendAdminStats for the same field's correct lock).
		b.Bot.statsMu.Lock()
		b.aiRequests++
		b.Bot.statsMu.Unlock()
		if b.tracker != nil {
			b.tracker.LogAIRequest(b.name)
		}

		// Get response from AI
		response, err := b.aiClient.Ask(ctx, question)
		if err != nil {
			// The raw error embeds the LM Studio URL (internal host/port); keep it out of the channel.
			log.Printf("irc[%s]: AI request failed: %v", b.name, err)
			b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: AI unavailable, try again later.", sender)))
			return
		}

		// sanitize caps the line at ircTextBudget bytes (on a rune boundary).
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: %s", sender, response)))
	}
}

// handleCTCPRequest handles CTCP requests and sends appropriate responses via NOTICE.
func (b *ircNetwork) handleCTCPRequest(sender, target, content string) {
	parts := strings.Fields(content)
	if len(parts) == 0 {
		return
	}

	command := strings.ToUpper(parts[0])

	if b.getCfg().Bot.Debug {
		log.Printf("[DEBUG] CTCP Request - Sender: %s, Command: %s", sender, command)
	}

	// Silent limit: unanswered CTCP floods can't get the bot killed for "Excess Flood".
	if rl, cfg := b.limiter(), b.getCfg().Bot.RateLimiting; rl != nil && cfg != nil && !rl.Allow(b.name, sender, "ctcp", cfg.Burst) {
		return
	}

	switch command {
	case "VERSION":
		response := fmt.Sprintf("\x01VERSION botIAask:%s:Go/ergochat\x01", b.version)
		b.transmit("NOTICE", sender, response)
	case "TIME":
		response := fmt.Sprintf("\x01TIME %s\x01", time.Now().Format(time.RFC1123))
		b.transmit("NOTICE", sender, response)
	case "UPTIME":
		response := fmt.Sprintf("\x01UPTIME %s\x01", b.GetUptime())
		b.transmit("NOTICE", sender, response)
	}
}

// transmit writes one PRIVMSG/NOTICE; tests replace it via testSend to capture output.
func (b *ircNetwork) transmit(command, target, message string) {
	if b.testSend != nil {
		b.testSend(command, target, message)
		return
	}
	if err := b.conn.Send(command, target, message); err != nil {
		log.Printf("irc[%s]: %s to %s not sent: %v", b.name, command, target, err)
	}
}

// sendPrivmsg paces and sends a PRIVMSG, and also logs the bot's own outbound messages.
func (b *ircNetwork) sendPrivmsg(target, message string) {
	b.pace.wait()
	b.transmit("PRIVMSG", target, message)
	logger.LogChannelEvent(b.name, target, logger.EventMessage, b.netCfg().Nickname, message, "")
}

// ircTextBudget is the byte cap passed to ircutils.SanitizeText in sanitize()
const ircTextBudget = 450

// sendPrivmsgMentionedLines sends PRIVMSGs of the form "@sender: " + each chunk of
// the given logical message parts, splitting long parts on word boundaries to stay
// within ircTextBudget.
func (b *ircNetwork) sendPrivmsgMentionedLines(target, sender string, parts ...string) {
	mention := fmt.Sprintf("@%s: ", sender)
	prefix := len([]byte(mention))
	if prefix > 200 {
		prefix = 200
	}
	budget := ircTextBudget - prefix
	if budget < 64 {
		budget = 64
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		for _, chunk := range splitUTF8ByByteBudget(p, budget) {
			if chunk == "" {
				continue
			}
			b.sendPrivmsg(target, b.sanitize(mention+chunk))
		}
	}
}

// splitUTF8ByByteBudget splits s into substrings, each of byte length at most max, without breaking runes.
func splitUTF8ByByteBudget(s string, max int) []string {
	if max < 1 {
		return nil
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if len([]byte(s)) <= max {
		return []string{s}
	}
	var res []string
	words := strings.Fields(s)
	var cur string
	flush := func() {
		t := strings.TrimSpace(cur)
		if t != "" {
			res = append(res, t)
		}
		cur = ""
	}
	for _, w := range words {
		if cur == "" {
			if len([]byte(w)) > max {
				flush()
				res = append(res, splitStringByRunesToByteBudget(w, max)...)
				continue
			}
			cur = w
			continue
		}
		trial := cur + " " + w
		if len([]byte(trial)) <= max {
			cur = trial
		} else {
			flush()
			if len([]byte(w)) > max {
				res = append(res, splitStringByRunesToByteBudget(w, max)...)
			} else {
				cur = w
			}
		}
	}
	flush()
	return res
}

// splitStringByRunesToByteBudget splits a single token (no spaces) to fit the byte cap.
func splitStringByRunesToByteBudget(s string, max int) []string {
	if max < 1 {
		return nil
	}
	if len([]byte(s)) <= max {
		return []string{s}
	}
	var res []string
	rest := s
	for len([]byte(rest)) > max {
		b := []byte(rest)
		i := 0
		for i < len(b) {
			_, w := utf8.DecodeRune(b[i:])
			if w == 0 {
				break
			}
			if len(b[:i+w]) > max {
				break
			}
			i += w
		}
		if i < 1 {
			_, w := utf8.DecodeRune(b)
			if w < 1 {
				w = 1
			}
			i = w
		}
		res = append(res, string(b[:i]))
		rest = string(b[i:])
	}
	rest = strings.TrimSpace(rest)
	if rest != "" {
		res = append(res, rest)
	}
	return res
}

// sendNotice paces and sends a NOTICE and logs it (e.g. join reminders).
func (b *ircNetwork) sendNotice(target, message string) {
	b.pace.wait()
	b.transmit("NOTICE", target, message)
	logger.LogChannelEvent(b.name, target, logger.EventNotice, b.netCfg().Nickname, message, "")
}

// notifyLoggedInAdminsPendingApprovals sends each logged-in admin (on this network) a
// NOTICE with paste/file queue depth.
func (b *ircNetwork) notifyLoggedInAdminsPendingApprovals(recipients []string) {
	msg := "Pending approvals: (uploads unavailable)."
	if b.uploadsDB != nil {
		pastes, err1 := b.uploadsDB.CountPendingPastes()
		files, err2 := b.uploadsDB.CountPendingFiles()
		if err1 != nil || err2 != nil {
			log.Printf("pending counts for admin NOTICE: %v %v", err1, err2)
			msg = "Pending approvals: could not read queue."
		} else {
			msg = fmt.Sprintf("Pending approvals: %d paste(s), %d file upload(s).", pastes, files)
		}
	}
	msg = b.sanitize(msg)
	for _, nick := range recipients {
		b.sendNotice(nick, msg)
	}
}

func truncateReminderNotice(s string, maxBytes int) string {
	if maxBytes <= 3 {
		return "..."
	}
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes-3] + "..."
}

// formatDuration formats a time.Duration into a human-readable string. Past 24h it rolls
// into days (dropping seconds, e.g. "2d3h15m") instead of an unreadable hour count like "50h3m12s".
func formatDuration(d time.Duration) string {
	days := int64(d.Hours()) / 24
	hours := int64(d.Hours()) % 24
	minutes := int64(d.Minutes()) % 60
	seconds := int64(d.Seconds()) % 60

	if days > 0 {
		return fmt.Sprintf("%dd%dh%dm", days, hours, minutes)
	} else if hours > 0 {
		return fmt.Sprintf("%dh%dm%ds", hours, minutes, seconds)
	} else if minutes > 0 {
		return fmt.Sprintf("%dm%ds", minutes, seconds)
	} else {
		return fmt.Sprintf("%ds", seconds)
	}
}

// sendAdminStats sends a multi-line snapshot for !stats (logged-in admins only).
func (b *ircNetwork) sendAdminStats(target, sender string) {
	b.statsMu.Lock()
	ct := b.connectionTime
	b.statsMu.Unlock()

	b.Bot.statsMu.Lock()
	aiN := b.aiRequests
	b.Bot.statsMu.Unlock()

	appU := formatDuration(time.Since(b.startTime))
	sessU := formatDuration(time.Since(ct))

	nCh := len(b.netCfg().Channels)
	nGo := runtime.NumGoroutine()

	b.ignoreMu.RLock()
	nIgn := 0
	for key := range b.ignoreList {
		if netName, _, ok := splitAdminSessionKey(key); ok && netName == b.name {
			nIgn++
		}
	}
	b.ignoreMu.RUnlock()

	b.loginsMu.RLock()
	nAdm := 0
	for key := range b.loggedInAdmins {
		if netName, _, ok := splitAdminSessionKey(key); ok && netName == b.name {
			nAdm++
		}
	}
	b.loginsMu.RUnlock()

	cfg := b.getCfg()

	// Line 1: BOT
	conn := statsColor(statsRed, "● offline")
	if b.isConnected() {
		conn = statsColor(statsGreen, "● online")
	}
	line1 := statsChip("12", "BOT") + " " + statsJoin(
		statsColor(statsWhite, meta.Version), statsKV("net", b.name), conn,
		statsKV("up", appU), statsKV("sess", sessU),
		statsColor(statsGray, runtime.Version()), statsKV("goroutines", strconv.Itoa(nGo)),
	)

	// Line 2: ACTIVITY (last 24h from the snapshot tracker)
	line2 := statsChip("13", "ACTIVITY") + " "
	if b.tracker != nil && b.tracker.IsEnabled() {
		hist, err := b.tracker.GetHistory(time.Now().Add(-24*time.Hour), b.name)
		if err != nil {
			log.Printf("stats: history: %v", err)
		}
		var msgs, acts, ai, joins, parts, peak int
		for _, e := range hist {
			msgs += e.Messages
			acts += e.Actions
			ai += e.AIRequests
			joins += e.Joins
			parts += e.Parts
			peak = max(peak, e.UserCount)
		}
		line2 += statsColor(statsGray, "24h:") + " " + statsJoin(
			statsKV("msgs", statsGroup(msgs)), statsKV("actions", statsGroup(acts)),
			statsKV("AI", statsGroup(ai)), statsKV("join/part", statsGroup(joins)+"/"+statsGroup(parts)),
			statsKV("peak users", statsGroup(peak)),
		)
	} else {
		line2 += statsColor(statsGray, "snapshots off")
	}
	line2 += " " + statsColor(statsGray, "· AI since start:") + " " + statsColor(statsWhite, statsGroup(aiN))

	// Line 3: CHANNELS
	line3 := statsChip("08", "CHANNELS") + " " + statsJoin(
		statsKV("joined", strconv.Itoa(nCh)), statsKV("ignored", strconv.Itoa(nIgn)), statsKV("admins", strconv.Itoa(nAdm)),
	)

	// Line 4: DATA
	pending, bookm, rem, pastes, files := -1, -1, -1, -1, -1
	if b.uploadsDB != nil {
		if n, err := b.uploadsDB.CountPendingApproval(); err != nil {
			log.Printf("stats: pending uploads: %v", err)
		} else {
			pending = n
		}
		if n, err := b.uploadsDB.CountApprovedPastes(); err != nil {
			log.Printf("stats: paste count: %v", err)
		} else {
			pastes = n
		}
		if n, err := b.uploadsDB.CountApprovedFiles(); err != nil {
			log.Printf("stats: file count: %v", err)
		} else {
			files = n
		}
	}
	if b.bookmarksDB != nil {
		if n, err := b.bookmarksDB.GetBookmarksCount(""); err != nil {
			log.Printf("stats: bookmarks: %v", err)
		} else {
			bookm = n
		}
		if n, err := b.bookmarksDB.CountReminders(); err != nil {
			log.Printf("stats: reminders: %v", err)
		} else {
			rem = n
		}
	}
	newsDB := -1
	if b.rssDB != nil {
		if n, err := b.rssDB.CountSeenNews(); err != nil {
			log.Printf("stats: news db: %v", err)
		} else {
			newsDB = n
		}
	}
	queue := statsNum(pending)
	if pending > 0 {
		queue = statsColor(statsYellow, statsGroup(pending))
	}
	line4 := statsChip("09", "DATA") + " " + statsJoin(
		statsColor(statsGray, "queue")+" "+queue,
		statsColor(statsGray, "bookmarks")+" "+statsNum(bookm),
		statsColor(statsGray, "reminders")+" "+statsNum(rem),
		statsColor(statsGray, "pastes")+" "+statsNum(pastes),
		statsColor(statsGray, "files")+" "+statsNum(files),
		statsColor(statsGray, "news rows")+" "+statsNum(newsDB),
	)

	// Line 5: SERVICES + HOST
	host := sysinfo.Collect(400 * time.Millisecond)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	hostParts := []string{
		statsColor(statsGray, "RSS") + " " + statsOnOffC(cfg.RSS.Enabled),
		statsColor(statsGray, "GitHub") + " " + statsOnOffC(cfg.GitHubTracker.Enabled) + statsColor(statsGray, fmt.Sprintf(" (%d repos)", len(cfg.GitHubTracker.Repos))),
		statsColor(statsGray, runtime.GOOS+"/"+runtime.GOARCH),
	}
	if host.CPUValid {
		hostParts = append(hostParts, statsPct("CPU", host.CPUPct))
	}
	if host.RAMAvailable != "" {
		hostParts = append(hostParts, statsPct("RAM", host.RAMUsedPct)+statsColor(statsGray, " ("+host.RAMAvailable+" free)"))
	}
	hostParts = append(hostParts, statsKV("heap", fmt.Sprintf("%d MB", ms.HeapAlloc>>20)))
	line5 := statsChip("06", "SYS") + " " + statsJoin(hostParts...)

	b.sendPrivmsgMentionedLines(target, sender, line1, line2, line3, line4, line5)
}

// sanitize cleans a string for IRC compatibility using ircutils.
func (b *Bot) sanitize(s string) string {
	// Use 512 as the standard IRC message limit (including overhead).
	// We use a slightly smaller limit for the text content itself to allow for prefixing.
	return ircutils.SanitizeText(s, ircTextBudget)
}

// refreshAdminsFor refreshes the tracker's admin data after nick joined/left/was kicked, but only
// when nick is a logged-in admin: for anyone else nothing in that data changes, and the refresh is
// O(channel members), which is too much to pay for every join/part of a busy network.
func (b *ircNetwork) refreshAdminsFor(nick string) {
	if b.tracker == nil {
		return
	}
	b.loginsMu.RLock()
	ok := b.loggedInAdmins[adminSessionKey(b.name, nick)]
	b.loginsMu.RUnlock()
	if ok {
		b.updateTrackerAdmins()
	}
}

// updateTrackerAdmins refreshes the shared stats.Tracker with this network's admin
// sessions and channel presence. stats.Tracker.UpdateAdminData is keyed by network,
// so this only replaces b.name's slice, not other networks' data.
func (b *ircNetwork) updateTrackerAdmins() {
	if b.tracker == nil {
		return
	}

	// One lock for the whole session table, then plain map lookups per member.
	adminSet := make(map[string]struct{})
	b.loginsMu.RLock()
	admins := make([]string, 0, len(b.loggedInAdmins))
	for key := range b.loggedInAdmins {
		if netName, nick, ok := splitAdminSessionKey(key); ok && netName == b.name {
			admins = append(admins, nick)
			adminSet[nick] = struct{}{} // already case-folded
		}
	}
	b.loginsMu.RUnlock()

	chanPresence := make(map[string][]string)
	if len(adminSet) > 0 {
		b.membersMu.RLock()
		for channel, members := range b.channelMembers {
			var chanAdmins []string
			for nick := range members {
				if _, ok := adminSet[bookmarks.IRCCaseFoldNick(nick)]; ok {
					chanAdmins = append(chanAdmins, nick)
				}
			}
			if len(chanAdmins) > 0 {
				chanPresence[channel] = chanAdmins
			}
		}
		b.membersMu.RUnlock()
	}

	b.tracker.UpdateAdminData(b.name, admins, chanPresence)
}

// RateLimiter implements rate limiting for IRC commands
type RateLimiter struct {
	mu        sync.RWMutex
	limits    map[string]*UserRateLimit
	window    time.Duration
	lastSweep time.Time // throttles evictStaleLocked to at most once per window
}

// UserRateLimit tracks rate limits for a specific user in a specific channel
type UserRateLimit struct {
	lastReset time.Time
	counts    map[string]int // channel -> count
}

// NewRateLimiter creates a new rate limiter with the given window
func NewRateLimiter(window time.Duration) *RateLimiter {
	return &RateLimiter{
		limits: make(map[string]*UserRateLimit),
		window: window,
	}
}

// Allow checks if a command is allowed under rate limiting rules: at most burst commands per
// window (config rate_limiting.burst; the older rate_limiting.limit setting is not used). network scopes the key so
// the same sender+target on two IRC networks don't share one budget — most commonly PMs,
// where target is the bot's own nickname and can be identical across networks, and the same
// channel name joined on two networks.
func (rl *RateLimiter) Allow(network, sender, target string, burst int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	rl.evictStaleLocked()

	key := network + "\x00" + sender + "\x00" + target
	now := time.Now()

	userLimit, exists := rl.limits[key]
	if !exists {
		userLimit = &UserRateLimit{
			lastReset: now,
			counts:    make(map[string]int),
		}
		rl.limits[key] = userLimit
	}

	if now.Sub(userLimit.lastReset) > rl.window {
		userLimit.lastReset = now
		userLimit.counts[target] = 0
	}

	userLimit.counts[target]++
	return userLimit.counts[target] <= burst
}

// evictStaleLocked drops entries untouched for 10x the window, so a long-lived process's
// rate limiter doesn't grow unboundedly with every sender+target it has ever seen. Runs at
// most once per window (checked against lastSweep) to keep the cost off the hot Allow() path.
// Caller must hold rl.mu.
func (rl *RateLimiter) evictStaleLocked() {
	now := time.Now()
	if !rl.lastSweep.IsZero() && now.Sub(rl.lastSweep) < rl.window {
		return
	}
	rl.lastSweep = now
	staleAfter := rl.window * 10
	for k, v := range rl.limits {
		if now.Sub(v.lastReset) > staleAfter {
			delete(rl.limits, k)
		}
	}
}

func generateToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}
