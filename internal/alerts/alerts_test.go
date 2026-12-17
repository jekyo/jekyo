package alerts

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jekyo/jekyo/internal/health"
)

func TestAdvance(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	p := []health.Problem{{Key: "backup/a/b", Summary: "overdue"}}

	s, m := Advance(State{}, p, now)
	if !m.Empty() {
		t.Fatalf("one sighting must stay quiet: %+v", m)
	}
	s, m = Advance(s, p, now.Add(5*time.Minute))
	if len(m.Firing) != 1 {
		t.Fatalf("second sighting must fire: %+v", m)
	}
	s, m = Advance(s, p, now.Add(10*time.Minute))
	if !m.Empty() {
		t.Fatalf("must not repeat: %+v", m)
	}
	s, m = Advance(s, p, now.Add(25*time.Hour))
	if len(m.Firing) != 1 {
		t.Fatalf("must remind after a day: %+v", m)
	}
	s, m = Advance(s, nil, now.Add(26*time.Hour))
	if len(m.Resolved) != 1 || len(s) != 0 {
		t.Fatalf("must resolve: %+v %+v", m, s)
	}

	// a blip nobody was told about needs no all-clear
	s, _ = Advance(State{}, p, now)
	if _, m = Advance(s, nil, now.Add(time.Minute)); !m.Empty() {
		t.Fatalf("unannounced problem resolved loudly: %+v", m)
	}
}

func TestPayload(t *testing.T) {
	m := Message{Firing: []health.Problem{{Key: "k", Summary: strings.Repeat("é", 3000)}}}
	raw, err := payload("https://discord.com/api/webhooks/1/x", "srv", m)
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]string
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(d["content"])); n != discordLimit {
		t.Errorf("discord content is %d runes", n)
	}
	raw, _ = payload("https://hooks.slack.com/services/x", "srv", m)
	if strings.Contains(string(raw), "firing") || !strings.Contains(string(raw), `"text"`) {
		t.Errorf("slack: %.80s", raw)
	}
	raw, _ = payload("https://example.com/hook", "srv", m)
	if !strings.Contains(string(raw), `"firing"`) || !strings.Contains(string(raw), `"server":"srv"`) {
		t.Errorf("generic: %.80s", raw)
	}
}

func TestSendHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusForbidden)
	}))
	url := srv.URL + "/secret-token"
	m := Message{Firing: []health.Problem{{Key: "k", Summary: "s"}}}
	if err := Send(srv.Client(), Config{Webhook: url}, m); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("rejected: %v", err)
	}
	srv.Close()
	if err := Send(http.DefaultClient, Config{Webhook: url}, m); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("unreachable: %v", err)
	}
}

func TestDiskProblems(t *testing.T) {
	df := `Filesystem     1024-blocks      Used Available Capacity Mounted on
/dev/sda1        100000000  91000000   9000000      91% /
/dev/sda1        100000000  91000000   9000000      91% /
/dev/sdb1        100000000  10000000  90000000      10% /storage`
	got := DiskProblems(df)
	if len(got) != 1 || got[0].Key != "disk//" || !strings.Contains(got[0].Summary, "91%") {
		t.Fatalf("%+v", got)
	}
}
