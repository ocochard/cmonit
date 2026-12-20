package db

import (
	"path/filepath"
	"testing"

	"github.com/ocochard/cmonit/internal/parser"
)

func statusWithEvents(evs ...parser.MonitEvent) *parser.MonitStatus {
	return &parser.MonitStatus{
		Server: parser.Server{ID: "h1", LocalHostname: "web01", Incarnation: 1, Uptime: 100, Poll: 30,
			HTTPD: parser.HTTPDInfo{Address: "127.0.0.1", Port: 2812}},
		Platform: parser.Platform{Name: "FreeBSD", CPU: 1},
		Events:   evs,
	}
}

// A replayed event (same host, service, subtype, collected time) is stored
// once; a different subtype or collected time is a new row.
func TestStoreMonitEventDedupe(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	ev := parser.MonitEvent{CollectedSec: 1700000000, CollectedUsec: 5, Service: "sys", Class: 2, Subtype: 28, State: 1, Message: "m"}
	other := ev
	other.Subtype = 26
	later := ev
	later.CollectedUsec = 6

	for i := 0; i < 3; i++ {
		if err := StoreMonitStatus(d, statusWithEvents(ev)); err != nil {
			t.Fatal(err)
		}
	}
	if err := StoreMonitStatus(d, statusWithEvents(other, later)); err != nil {
		t.Fatal(err)
	}

	var n, sub int
	d.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	if n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
	d.QueryRow(`SELECT event_type FROM events WHERE event_subtype = 28 LIMIT 1`).Scan(&sub)
	if sub != 2 {
		t.Fatalf("event_type = %d, want legacy class 2", sub)
	}
}

func TestMigrateV18AddsEventColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	d, err := InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(`DROP INDEX idx_events_dedupe`)
	for _, c := range []string{"event_subtype", "state", "collected_us"} {
		if _, err := d.Exec("ALTER TABLE events DROP COLUMN " + c); err != nil {
			t.Fatal(err)
		}
	}
	rollBackVersionTo(t, d, 18)
	d.Close()

	d, err = InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('events') WHERE name IN ('event_subtype','state','collected_us')`).Scan(&n)
	if n != 3 {
		t.Fatalf("columns = %d, want 3", n)
	}
	if v, _ := getSchemaVersion(d); v != currentSchemaVersion {
		t.Fatalf("version = %d", v)
	}
}

func TestStoreSystemMetricsOptionalStealAndPaging(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	steal := 4.5
	for _, tc := range []struct {
		host   string
		steal  *float64
		paging *parser.PagingUsage
		want   int
	}{
		{"with", &steal, &parser.PagingUsage{In: 3, Out: 8}, 6},
		{"without", nil, nil, 0},
	} {
		st := statusWithEvents()
		st.Server.ID = tc.host
		st.Server.LocalHostname = tc.host
		st.Services = []parser.Service{{
			Name: "sys", Type: 5, Monitor: 1, CollectedSec: 1700000000,
			System: &parser.SystemMetrics{CPU: parser.CPUUsage{Steal: tc.steal, HardIRQ: tc.steal, SoftIRQ: tc.steal, Guest: tc.steal}, Paging: tc.paging},
		}}
		if err := StoreMonitStatus(d, st); err != nil {
			t.Fatal(err)
		}
		var n int
		d.QueryRow(`SELECT COUNT(*) FROM metric_series WHERE host_id = ? AND
			((metric_type = 'cpu' AND metric_name IN ('steal','hardirq','softirq','guest')) OR metric_type = 'paging')`, tc.host).Scan(&n)
		if n != tc.want {
			t.Errorf("%s: series = %d, want %d", tc.host, n, tc.want)
		}
	}

	var v float64
	d.QueryRow(`SELECT value FROM latest_metrics WHERE host_id = 'with' AND metric_type = 'paging' AND metric_name = 'out'`).Scan(&v)
	if v != 8 {
		t.Errorf("latest paging out = %v, want 8", v)
	}
}
