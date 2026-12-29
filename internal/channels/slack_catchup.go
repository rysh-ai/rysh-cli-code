// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
)

// ASSIST-HOSTED c (design 144 D9, catch-up): Socket Mode delivers only what
// happens while connected, so a direct message sent while the adapter was
// stopped (an asleep assistant the server woke for exactly that message) or
// disconnected is never delivered. On every connect the adapter reads the
// bot's DM histories after its cursor and hands each message to
// handleEventsAPI as a message event: the same filters, allow-list, metadata
// and pairing gate as a live one, never a side path.

// slackCatchUpPages bounds conversations.list paging on a catch-up.
const slackCatchUpPages = 5

// slackCursor is kept in .rysh/channel-state/slack-cursor/<team>-<bot>.json
// (mode 0600): channel ids and message ts only, never text or a token.
type slackCursor struct {
	// Channels is the newest handled ts per DM channel.
	Channels map[string]string `json:"channels"`
	// Base is when the cursor was made: a DM channel with no entry is read
	// from here, so the first start never replays older history. The first
	// start reads no history at all: a baseline read could take in a message
	// that arrives right after the connect and then drop it as handled.
	Base string `json:"base"`

	account string
}

// loadCursor reads the cursor for this bot install (team + bot user).
func (s *SlackAdapter) loadCursor(team, botUser string) {
	c := &slackCursor{account: team + "-" + botUser}
	found := loadChannelState("slack-cursor", c.account, c) && c.Base != ""
	if !found {
		c.Channels, c.Base = nil, slackTS(time.Now())
	}
	if c.Channels == nil {
		c.Channels = map[string]string{}
	}
	s.curMu.Lock()
	defer s.curMu.Unlock()
	s.cursor = c
	s.curClosed = false
	if !found {
		s.saveCursorLocked()
	}
}

// admitTS reports whether the direct message ts in channel is newer than the
// cursor and, when it is, records it.
func (s *SlackAdapter) admitTS(channel, ts string) bool {
	s.curMu.Lock()
	defer s.curMu.Unlock()
	c := s.cursor
	if c == nil {
		return true
	}
	if !tsAfter(ts, c.Channels[channel]) {
		return false
	}
	c.Channels[channel] = ts
	s.saveCursorLocked()
	return true
}

func (s *SlackAdapter) saveCursorLocked() {
	if s.curClosed {
		return
	}
	c := s.cursor
	if err := saveChannelState("slack-cursor", c.account, c); err != nil {
		slog.Warn("slack: saving the catch-up cursor failed", "err", err)
	}
}

// catchUp reads, for each of the bot's DM channels, the top-level messages
// after the cursor (at most the newest slackCatchUpMax; older ones are
// skipped for good) and hands them to handleEventsAPI oldest first. A
// channel with no entry is read from the cursor's Base. Thread replies sent while stopped are not read (known limit).
func (s *SlackAdapter) catchUp(ctx context.Context) {
	s.mu.RLock()
	client, home := s.client, s.homeTeamID
	s.mu.RUnlock()
	s.curMu.Lock()
	c := s.cursor
	s.curMu.Unlock()
	if client == nil || c == nil {
		return
	}
	ims, err := slackDMChannels(ctx, client)
	if err != nil {
		slog.Warn("slack: catch-up could not list direct messages", "err", err)
		return
	}
	for _, ch := range ims {
		if ctx.Err() != nil {
			return
		}
		s.curMu.Lock()
		oldest := c.Channels[ch]
		if oldest == "" {
			oldest = c.Base
		}
		s.curMu.Unlock()
		hist, err := client.GetConversationHistoryContext(ctx, &slack.GetConversationHistoryParameters{
			ChannelID: ch, Oldest: oldest, Limit: slackCatchUpMax,
		})
		if err != nil {
			slog.Warn("slack: catch-up could not read a direct message history", "channel", ch, "err", err)
			continue
		}
		if hist.HasMore {
			slog.Info("slack: catch-up capped, older direct messages skipped", "channel", ch, "max", slackCatchUpMax)
		}
		for i := len(hist.Messages) - 1; i >= 0; i-- {
			m := hist.Messages[i]
			if !tsAfter(m.Timestamp, oldest) {
				continue
			}
			s.handleEventsAPI(slackevents.EventsAPIEvent{
				Type:   slackevents.CallbackEvent,
				TeamID: home,
				InnerEvent: slackevents.EventsAPIInnerEvent{Type: "message", Data: &slackevents.MessageEvent{
					Type: "message", User: m.User, BotID: m.BotID, SubType: m.SubType, Text: m.Text,
					TimeStamp: m.Timestamp, ThreadTimeStamp: m.ThreadTimestamp,
					Channel: ch, ChannelType: "im", UserTeam: m.Team,
				}},
			})
		}
	}
	s.curMu.Lock()
	s.saveCursorLocked()
	s.curMu.Unlock()
}

// slackDMChannels lists the bot's 1:1 DM channel ids (conversations.list
// types=im, at most slackCatchUpPages pages).
func slackDMChannels(ctx context.Context, client *slack.Client) ([]string, error) {
	var ids []string
	cursor := ""
	for page := 0; page < slackCatchUpPages; page++ {
		chans, next, err := client.GetConversationsContext(ctx, &slack.GetConversationsParameters{
			Types: []string{"im"}, Limit: 200, Cursor: cursor, ExcludeArchived: true,
		})
		if err != nil {
			return nil, err
		}
		for _, c := range chans {
			ids = append(ids, c.ID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return ids, nil
}

// slackTS renders t as a Slack ts.
func slackTS(t time.Time) string {
	return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000)
}

// tsAfter reports whether Slack ts a is later than b ("" is before every ts;
// an unparsable a is never later).
func tsAfter(a, b string) bool {
	as, af, ok := parseSlackTS(a)
	if !ok {
		return false
	}
	bs, bf, ok := parseSlackTS(b)
	if !ok {
		return true
	}
	return as > bs || (as == bs && af > bf)
}

func parseSlackTS(ts string) (sec, frac int64, ok bool) {
	whole, part, _ := strings.Cut(ts, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || sec < 0 {
		return 0, 0, false
	}
	if part != "" {
		if len(part) > 6 {
			return 0, 0, false
		}
		part += strings.Repeat("0", 6-len(part))
		if frac, err = strconv.ParseInt(part, 10, 64); err != nil || frac < 0 {
			return 0, 0, false
		}
	}
	return sec, frac, true
}
