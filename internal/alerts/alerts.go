// Package alerts turns health problems into webhook messages. It runs on
// the server itself (a systemd timer), so it can still report when the
// cluster is the thing that is down.
package alerts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jekyo/jekyo/internal/health"
)

const (
	// confirmAfter is how many consecutive checks must see a problem
	// before anyone is told; restarts and deploys clear up on their own.
	confirmAfter = 2
	// remindAfter repeats a problem nobody has fixed.
	remindAfter = 24 * time.Hour
	// DiskWarnPct is the usage above which a disk is reported. The kubelet
	// starts evicting pods at 85% by default.
	DiskWarnPct = 80
)

// Config is what the server-side runner reads.
type Config struct {
	Webhook string   `json:"webhook"`
	Server  string   `json:"server"`          // how messages name this server
	Disks   []string `json:"disks,omitempty"` // paths whose filesystems are watched
}

// ParseWebhook rejects anything that is not a postable URL. The error never
// repeats the URL: it is a credential.
func ParseWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("the webhook must be a full http(s) URL")
	}
	return nil
}

// Entry tracks one problem between checks.
type Entry struct {
	Summary  string    `json:"summary"`
	Since    time.Time `json:"since"`
	Seen     int       `json:"seen"`
	Notified time.Time `json:"notified,omitempty"`
}

// State is every problem currently known, by key.
type State map[string]Entry

// Message is what a check has to say; empty means nothing to send.
type Message struct {
	Firing   []health.Problem `json:"firing"`
	Resolved []health.Problem `json:"resolved"`
}

func (m Message) Empty() bool { return len(m.Firing) == 0 && len(m.Resolved) == 0 }

// Advance folds one check into the state. The returned state assumes the
// message is delivered; keep the old one when it is not, so it is retried.
func Advance(prev State, problems []health.Problem, now time.Time) (State, Message) {
	next := State{}
	var msg Message
	for _, p := range problems {
		e, known := prev[p.Key]
		if !known {
			e.Since = now
		}
		e.Summary = p.Summary
		e.Seen++
		if e.Seen >= confirmAfter && now.Sub(e.Notified) >= remindAfter {
			e.Notified = now
			msg.Firing = append(msg.Firing, p)
		}
		next[p.Key] = e
	}
	for key, e := range prev {
		if _, still := next[key]; !still && !e.Notified.IsZero() {
			msg.Resolved = append(msg.Resolved, health.Problem{Key: key, Summary: e.Summary})
		}
	}
	sort.Slice(msg.Resolved, func(i, j int) bool { return msg.Resolved[i].Key < msg.Resolved[j].Key })
	return next, msg
}

// Text renders a message for humans.
func (m Message) Text(server string) string {
	var b strings.Builder
	if len(m.Firing) > 0 {
		fmt.Fprintf(&b, "JEKYO %s needs attention:\n", server)
		for _, p := range m.Firing {
			fmt.Fprintf(&b, "- %s\n", p.Summary)
		}
	}
	if len(m.Resolved) > 0 {
		fmt.Fprintf(&b, "JEKYO %s resolved:\n", server)
		for _, p := range m.Resolved {
			fmt.Fprintf(&b, "- %s\n", p.Summary)
		}
	}
	return strings.TrimSpace(b.String())
}

// discordLimit is Discord's maximum message length.
const discordLimit = 2000

// payload shapes the body for the receiver. Slack (and Mattermost) read
// "text", Discord reads "content"; anything else also gets the structure.
func payload(webhook, server string, m Message) ([]byte, error) {
	text := m.Text(server)
	host := ""
	if u, err := url.Parse(webhook); err == nil {
		host = u.Hostname()
	}
	switch {
	case host == "discord.com" || host == "discordapp.com":
		if r := []rune(text); len(r) > discordLimit {
			text = string(r[:discordLimit-1]) + "…"
		}
		return json.Marshal(map[string]string{"content": text})
	case host == "hooks.slack.com":
		return json.Marshal(map[string]string{"text": text})
	}
	return json.Marshal(struct {
		Text   string `json:"text"`
		Server string `json:"server"`
		Message
	}{text, server, m})
}

// Send posts a message. Errors never contain the URL.
func Send(client *http.Client, cfg Config, m Message) error {
	body, err := payload(cfg.Webhook, cfg.Server, m)
	if err != nil {
		return err
	}
	resp, err := client.Post(cfg.Webhook, "application/json", bytes.NewReader(body))
	if err != nil {
		if ue, ok := err.(*url.Error); ok {
			err = ue.Err
		}
		return fmt.Errorf("posting to the webhook: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("the webhook answered %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}
	return nil
}

// DiskProblems reads `df -P` output; filesystems listed twice (two paths
// on one disk) are reported once.
func DiskProblems(df string) []health.Problem {
	seen := map[string]bool{}
	var out []health.Problem
	for _, line := range strings.Split(df, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || !strings.HasSuffix(f[4], "%") {
			continue
		}
		used, err := strconv.Atoi(strings.TrimSuffix(f[4], "%"))
		device, mount := f[0], strings.Join(f[5:], " ")
		if err != nil || used < DiskWarnPct || seen[device] {
			continue
		}
		seen[device] = true
		out = append(out, health.Problem{Key: "disk/" + mount, Summary: fmt.Sprintf("disk %s is %d%% full", mount, used)})
	}
	return out
}
