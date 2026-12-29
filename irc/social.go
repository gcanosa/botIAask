package irc

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"botIAask/bookmarks"
	"botIAask/internal/guard"
	"botIAask/lurkquest"

	"github.com/ergochat/irc-go/ircmsg"
)

// --- pending !tell cache (avoids a DB hit on every channel line) ---

// hasPendingTell/markPendingTell/clearPendingTell/tellPending are keyed by
// adminSessionKey(network, nick) so a nick's pending-tell cache doesn't bleed across
// networks (the underlying tells are stored per-network too, see bookmarks.Tell).
func (b *Bot) hasPendingTell(network, nick string) bool {
	b.tellMu.RLock()
	defer b.tellMu.RUnlock()
	_, ok := b.tellPending[adminSessionKey(network, nick)]
	return ok
}

func (b *Bot) markPendingTell(network, nick string) {
	b.tellMu.Lock()
	b.tellPending[adminSessionKey(network, nick)] = struct{}{}
	b.tellMu.Unlock()
}

func (b *Bot) clearPendingTell(network, nick string) {
	b.tellMu.Lock()
	delete(b.tellPending, adminSessionKey(network, nick))
	b.tellMu.Unlock()
}

// loadPendingTells primes the pending-tell cache for every configured network at
// startup (called once from Bot.Start(), before any network may be connected yet).
func (b *Bot) loadPendingTells() {
	if b.bookmarksDB == nil {
		return
	}
	b.tellMu.Lock()
	defer b.tellMu.Unlock()
	for _, netCfg := range b.getCfg().IRC.Networks {
		folds, err := b.bookmarksDB.PendingTellFolds(netCfg.Name)
		if err != nil {
			log.Printf("tell: load pending for %s: %v", netCfg.Name, err)
			continue
		}
		for _, f := range folds {
			b.tellPending[netCfg.Name+"\x00"+f] = struct{}{}
		}
	}
}

// isUserOnline reports whether nick is currently in any channel on this network.
func (b *ircNetwork) isUserOnline(nick string) bool { return b.presence(nick, "") != "" }

// presence is "here" when nick is in channel, "online" when in another one the bot is in, else "".
func (b *ircNetwork) presence(nick, channel string) (where string) {
	fold := bookmarks.IRCCaseFoldNick(nick)
	b.membersMu.RLock()
	defer b.membersMu.RUnlock()
	for name, members := range b.channelMembers {
		for m := range members {
			if bookmarks.IRCCaseFoldNick(m) != fold {
				continue
			}
			if strings.EqualFold(name, channel) {
				return "here"
			}
			where = "online"
		}
	}
	return where
}

// seenTargets returns the channel to record (empty for a PM) and the target to
// reply to (the channel for channel messages, the sender's nick for a PM).
func seenTargets(target, sender string) (channel, reply string) {
	if ircChannelTarget(target) {
		return target, target
	}
	return "", sender
}

// seenStoredText is what !seen may remember of a line: text said outside a channel (a PM to the
// bot) is private and never stored.
func seenStoredText(channel, message string) string {
	if channel == "" {
		return ""
	}
	return message
}

// seenDetail renders the ", saying: ..." / " (join)" suffix for !seen. The text is only repeated in
// the channel it was said in, so asking elsewhere can't read a private or keyed channel.
func seenDetail(s bookmarks.Seen, askedIn string) string {
	if s.Action == "message" && s.Message != "" {
		if s.Channel != "" && strings.EqualFold(s.Channel, askedIn) {
			return fmt.Sprintf(`, saying: %s`, truncateReminderNotice(s.Message, 120))
		}
		return ""
	}
	if s.Action != "" {
		return fmt.Sprintf(" (%s)", s.Action)
	}
	return ""
}

// --- last-seen tracking ---

// recordSeen updates the last-seen record for the sender of e; never blocks command flow on error.
// ponytail: one UPSERT per channel line; fine at IRC volume. Batch only if write load ever shows up.
func (b *ircNetwork) recordSeen(e ircmsg.Message, channel, action, message string) {
	who := whoSent(e)
	if b.bookmarksDB == nil || who.Nick == "" {
		return
	}
	if bookmarks.IRCCaseFoldNick(who.Nick) == bookmarks.IRCCaseFoldNick(b.netCfg().Nickname) {
		return // don't track the bot itself
	}
	if err := b.bookmarksDB.RecordSeen(bookmarks.Seen{Network: b.name, Nick: who.Nick, Channel: channel, Action: action,
		Message: seenStoredText(channel, message), Account: who.Account, User: who.User, Host: who.Host}); err != nil && b.getCfg().Bot.Debug {
		log.Printf("[DEBUG] recordSeen: %v", err)
	}
}

// --- !tell delivery ---

const maxTellsPerTarget = 5 // pending !tell cap per recipient, so one user can't queue a flood

// deliverTellsAsync delivers pending tells off the IRC read loop (sending is paced and may wait);
// the cheap "anything pending?" check stays synchronous so ordinary chat costs nothing.
func (b *ircNetwork) deliverTellsAsync(nick, replyTarget string) {
	if b.bookmarksDB == nil || !b.hasPendingTell(b.name, nick) {
		return
	}
	guard.Go("tell delivery", func() { b.deliverTells(nick, replyTarget) })
}

// deliverTells flushes any pending !tell messages for nick (on this network) to
// replyTarget (the channel they spoke/joined in, or their nick for a PM).
func (b *ircNetwork) deliverTells(nick, replyTarget string) {
	if b.bookmarksDB == nil || !b.hasPendingTell(b.name, nick) {
		return
	}
	tells, err := b.bookmarksDB.TakeTells(b.name, nick)
	if err != nil {
		log.Printf("tell: take for %s: %v", nick, err)
		return
	}
	b.clearPendingTell(b.name, nick)
	for _, t := range tells {
		b.sendPrivmsg(replyTarget, fmt.Sprintf("%s: %s left a message %s ago: %s",
			nick, t.FromNick, humanizeSince(t.CreatedAt), t.Message))
	}
}

// --- command handlers ---

// handleTellCommand: !tell <nick> <message> — store a message delivered when <nick> is next seen.
func (b *ircNetwork) handleTellCommand(target, sender, message string) {
	if b.bookmarksDB == nil {
		b.sendPrivmsg(target, "Bookmarks database not initialized.")
		return
	}
	body := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"tell"))
	fields := strings.SplitN(body, " ", 2)
	if len(fields) < 2 || strings.TrimSpace(fields[0]) == "" || strings.TrimSpace(fields[1]) == "" {
		b.sendPrivmsg(target, fmt.Sprintf("Usage: %stell <nick> <message>", b.pfx()))
		return
	}
	toNick := strings.TrimSpace(fields[0])
	note := strings.TrimSpace(fields[1])

	if bookmarks.IRCCaseFoldNick(toNick) == bookmarks.IRCCaseFoldNick(b.netCfg().Nickname) {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: I'm right here.", sender))
		return
	}
	if bookmarks.IRCCaseFoldNick(toNick) == bookmarks.IRCCaseFoldNick(sender) {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: Talking to yourself? Use %sreminder.", sender, b.pfx()))
		return
	}

	if n, err := b.bookmarksDB.CountTellsFor(b.name, toNick); err == nil && n >= maxTellsPerTarget {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: %s already has %d messages waiting.", sender, toNick, n))
		return
	}
	// Delivery is one PRIVMSG: keep the whole line well under the 512-byte IRC limit (longer
	// lines are dropped by the client library, after the tell was already consumed).
	note = strings.ToValidUTF8(truncateReminderNotice(note, 300), "")

	if _, err := b.bookmarksDB.AddTell(b.name, sender, toNick, note); err != nil {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: Error storing message: %v", sender, err))
		return
	}
	b.markPendingTell(b.name, toNick)
	b.sendPrivmsg(target, fmt.Sprintf("@%s: I'll tell %s when they're next around.", sender, toNick))
}

// handleSeenCommand: !seen <nick> — report when a nick was last observed on this network.
func (b *ircNetwork) handleSeenCommand(target, sender, message string) {
	if b.bookmarksDB == nil {
		b.sendPrivmsg(target, "Bookmarks database not initialized.")
		return
	}
	nick := strings.TrimSpace(strings.TrimPrefix(message, b.pfx()+"seen"))
	if nick == "" {
		b.sendPrivmsg(target, fmt.Sprintf("Usage: %sseen <nick>", b.pfx()))
		return
	}
	if bookmarks.IRCCaseFoldNick(nick) == bookmarks.IRCCaseFoldNick(sender) {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: You're right here.", sender))
		return
	}
	s, ok, err := b.bookmarksDB.GetSeen(b.name, nick)
	if err != nil {
		b.sendPrivmsg(target, fmt.Sprintf("@%s: Error: %v", sender, err))
		return
	}
	online := b.presence(nick, target)
	text := ""
	switch {
	case !ok && online == "":
		text = "I haven't seen " + nick
	case !ok:
		text = fmt.Sprintf("%s is %s now", nick, online)
	case online != "" && s.Action == "nick": // was somebody else for a while
		text = fmt.Sprintf("%s is %s now", s.Nick, online)
	case online != "":
		text = fmt.Sprintf("%s is %s now, last active %s", s.Nick, online, seenWhen(s, target))
	default:
		text = b.seenAway(s, target)
	}
	b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: %s.", sender, text)))
}

// seenWhen is "5h ago in #chan, saying: ...".
func seenWhen(s bookmarks.Seen, askedIn string) string {
	where := ""
	if ircChannelTarget(s.Channel) {
		where = " in " + s.Channel
	}
	return humanizeSince(s.LastSeen) + " ago" + where + seenDetail(s, askedIn)
}

// seenAway answers for a nick nobody is using now: what it did last, following nick changes, and
// who looks like the same person since. That last part is a guess, and says so; why it matches (the
// login or host) stays private.
func (b *ircNetwork) seenAway(s bookmarks.Seen, askedIn string) string {
	asked, renamed := s, ""
	for range 5 {
		if s.Action != "nick" || bookmarks.IRCCaseFoldNick(s.Message) == bookmarks.IRCCaseFoldNick(asked.Nick) {
			break
		}
		renamed = fmt.Sprintf("%s changed nick to %s %s ago", asked.Nick, s.Message, humanizeSince(s.LastSeen))
		if online := b.presence(s.Message, askedIn); online != "" {
			return renamed + ", and is " + online + " now"
		}
		next, ok, err := b.bookmarksDB.GetSeen(b.name, s.Message)
		if err != nil || !ok || next.LastSeen.Before(s.LastSeen) {
			break
		}
		s = next
	}
	text := fmt.Sprintf("%s was last seen %s", s.Nick, seenWhen(s, askedIn))
	switch {
	case s.Action == "nick":
		text = renamed
	case renamed != "":
		text = renamed + "; " + text
	}
	if other := b.seenAlias(s, asked.Nick, askedIn); other != "" {
		text += ". " + other + ", looks like the same person"
	}
	return text
}

// seenAlias finds who s may be now: somebody with the same login, or with a similar nick from the
// same host, who is online (they often join before the old connection times out) or was seen later.
// Online ones go first, then the latest.
func (b *ircNetwork) seenAlias(s bookmarks.Seen, asked, askedIn string) string {
	others, err := b.bookmarksDB.SeenLike(s)
	if err != nil {
		log.Printf("irc[%s]: seen: %v", b.name, err)
		return ""
	}
	who := func(s bookmarks.Seen) lurkquest.Who {
		return lurkquest.Who{Nick: s.Nick, User: s.User, Host: s.Host, Account: s.Account}
	}
	found, latest, isOnline := "", time.Time{}, false
	for _, o := range others {
		nick := o.Nick
		if o.Action == "nick" {
			nick = o.Message
		}
		if bookmarks.IRCCaseFoldNick(nick) == bookmarks.IRCCaseFoldNick(asked) {
			continue
		}
		online, gap := b.presence(nick, askedIn), o.LastSeen.Sub(s.LastSeen)
		if online == "" && gap <= 0 || !lurkquest.SamePerson(who(s), who(o), gap.Abs() < 24*time.Hour) {
			continue
		}
		if found != "" && (isOnline && online == "" || isOnline == (online != "") && !o.LastSeen.After(latest)) {
			continue
		}
		latest, isOnline = o.LastSeen, online != ""
		if isOnline {
			found = nick + ", " + online + " now"
		} else {
			found = nick + ", seen " + humanizeSince(o.LastSeen) + " ago"
		}
	}
	return found
}

// --- timed-reminder scheduler ---

// startReminderScheduler fires timed reminders that have come due, delivered on
// whichever network the reminder was created on. Runs for the life of the process;
// reuses each network's persistent connection across reconnects.
func (b *Bot) startReminderScheduler() {
	b.loadPendingTells()
	guard.Go("reminder scheduler", func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			if b.bookmarksDB == nil || !b.IsConnected() {
				continue
			}
			due, err := b.bookmarksDB.DueReminders(time.Now())
			if err != nil {
				log.Printf("reminder scheduler: %v", err)
				continue
			}
			for _, r := range due {
				// networkOrDefault (not network): legacy rows predating multi-network
				// support carry Network == "" and must still resolve to a live network
				// instead of being silently demoted to on-join forever.
				net := b.networkOrDefault(r.Network)
				if net != nil && net.isUserOnline(r.OwnerNick) {
					net.sendNotice(r.OwnerNick, fmt.Sprintf("[Reminder %s] %s", r.PublicID, truncateReminderNotice(r.Note, 380)))
					if _, err := b.bookmarksDB.DeleteReminder(r.Network, r.OwnerNick, r.PublicID); err != nil {
						log.Printf("reminder scheduler: delete %s: %v", r.PublicID, err)
					}
				} else {
					// Owner offline (or network not live): demote to on-join so it isn't lost.
					if err := b.bookmarksDB.ClearReminderDue(r.PublicID); err != nil {
						log.Printf("reminder scheduler: demote %s: %v", r.PublicID, err)
					}
				}
			}
		}
	})
}

// --- helpers ---

// parseReminderDelay parses a delay token like "0", "30s", "15m", "2h", "1h30m", "3d".
// Returns (0, true) for "0" (legacy on-join). Returns ok=false if not a duration.
func parseReminderDelay(tok string) (time.Duration, bool) {
	tok = strings.TrimSpace(strings.ToLower(tok))
	if tok == "" {
		return 0, false
	}
	if tok == "0" {
		return 0, true
	}
	if days, ok := strings.CutSuffix(tok, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
		return 0, false
	}
	if d, err := time.ParseDuration(tok); err == nil && d > 0 {
		return d, true
	}
	return 0, false
}

// humanizeSince renders a coarse "2h", "3d", "5m" style age for the given past time.
func humanizeSince(t time.Time) string {
	return humanizeDuration(time.Since(t))
}

// humanizeDuration renders a coarse single-unit duration ("5m", "2h", "3d").
func humanizeDuration(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// maxJoinReminders is how many on-join reminders are delivered at once; the rest wait for !reminder list.
const maxJoinReminders = 5

// deliverJoinReminders sends nick's on-join reminders (as NOTICEs) and any pending tells.
func (b *ircNetwork) deliverJoinReminders(nick, channel string) {
	rems, err := b.bookmarksDB.ListJoinReminders(b.name, nick)
	if err != nil {
		if b.getCfg().Bot.Debug {
			log.Printf("[DEBUG] ListJoinReminders on JOIN: %v", err)
		}
	} else {
		const maxJoinNoteBytes = 380
		extra := max(len(rems)-maxJoinReminders, 0)
		for _, r := range rems[:len(rems)-extra] {
			b.sendNotice(nick, fmt.Sprintf("[Reminder %s] %s", r.PublicID, truncateReminderNotice(r.Note, maxJoinNoteBytes)))
		}
		if extra > 0 {
			b.sendNotice(nick, fmt.Sprintf("(+%d more reminders: %sreminder list)", extra, b.pfx()))
		}
	}
	b.deliverTells(nick, channel)
}
