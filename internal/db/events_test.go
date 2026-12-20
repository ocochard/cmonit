package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ocochard/cmonit/internal/alert"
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

// A host keyed "<hostname>-0" (parser read neither id nor incarnation) is
// re-keyed to the agent's real ID with its history, on the first post that has it.
func TestAdoptLegacyHostID(t *testing.T) {
	d, err := InitDB(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	mk := func(id string, inc int64) *parser.MonitStatus {
		return &parser.MonitStatus{
			Server:   parser.Server{ID: id, LocalHostname: "web01", Incarnation: inc, Uptime: 100, Poll: 30, Version: "6.1.0", HTTPD: parser.HTTPDInfo{Address: "127.0.0.1", Port: 2812}},
			Platform: parser.Platform{Name: "FreeBSD", CPU: 1},
			Services: []parser.Service{{Name: "sys", Type: 5, Monitor: 1, CollectedSec: 1700000000,
				System: &parser.SystemMetrics{CPU: parser.CPUUsage{User: 1}}}},
			Events: []parser.MonitEvent{{CollectedSec: 1700000000, Service: "sys", Class: 2, Subtype: 28}},
		}
	}

	if err := StoreMonitStatus(d, mk("", 0)); err != nil {
		t.Fatal(err)
	}
	var id string
	d.QueryRow(`SELECT id FROM hosts`).Scan(&id)
	if id != "web01-0" {
		t.Fatalf("legacy host id = %q", id)
	}

	if err := StoreMonitStatus(d, mk("abc123", 1700000000)); err != nil {
		t.Fatal(err)
	}
	var hosts, old int
	d.QueryRow(`SELECT COUNT(*), SUM(id = 'abc123') FROM hosts`).Scan(&hosts, &old)
	if hosts != 1 || old != 1 {
		t.Fatalf("hosts = %d, abc123 = %d; want 1, 1", hosts, old)
	}
	for _, tbl := range []string{"services", "metric_series", "latest_metrics", "events"} {
		var legacy, moved int
		d.QueryRow(`SELECT COALESCE(SUM(host_id = 'web01-0'),0), COALESCE(SUM(host_id = 'abc123'),0) FROM `+tbl).Scan(&legacy, &moved)
		if legacy != 0 || moved == 0 {
			t.Errorf("%s: legacy rows %d, moved rows %d", tbl, legacy, moved)
		}
	}
	var inc int64
	var ver string
	d.QueryRow(`SELECT incarnation, version FROM hosts`).Scan(&inc, &ver)
	if inc != 1700000000 || ver != "6.1.0" {
		t.Errorf("incarnation %d version %q", inc, ver)
	}

	// Idempotent: a further post changes nothing.
	if err := StoreMonitStatus(d, mk("abc123", 1700000000)); err != nil {
		t.Fatal(err)
	}
	d.QueryRow(`SELECT COUNT(*) FROM hosts`).Scan(&hosts)
	if hosts != 1 {
		t.Fatalf("hosts after repeat = %d", hosts)
	}
}

// The real Monit 6.1.0 document stores without errors under its own ID.
func TestStoreMonit61Fixture(t *testing.T) {
	data, err := os.ReadFile("../parser/testdata/monit-6.1.0-status2.xml")
	if err != nil {
		t.Fatal(err)
	}
	st, err := parser.ParseMonitXML(data)
	if err != nil {
		t.Fatal(err)
	}
	d, err := InitDB(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := StoreMonitStatus(d, st); err != nil {
		t.Fatal(err)
	}
	var id, ver string
	var n int
	d.QueryRow(`SELECT id, version FROM hosts`).Scan(&id, &ver)
	d.QueryRow(`SELECT COUNT(*) FROM services`).Scan(&n)
	if id != "0123456789abcdef0123456789abcdef" || ver != "6.1.0" || n != 7 {
		t.Fatalf("host %q version %q services %d", id, ver, n)
	}
}

// The waiting program check (`every` cron, monitor 5) used to fail the services
// CHECK constraint and, with it, never be stored.
func TestStoreMonit61EveryFixture(t *testing.T) {
	data, err := os.ReadFile("../parser/testdata/monit-6.1.0-every-status2.xml")
	if err != nil {
		t.Fatal(err)
	}
	st, err := parser.ParseMonitXML(data)
	if err != nil {
		t.Fatal(err)
	}
	d, err := InitDB(filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := StoreMonitStatus(d, st); err != nil {
		t.Fatal(err)
	}
	var n, monitor int
	d.QueryRow(`SELECT COUNT(*) FROM services`).Scan(&n)
	d.QueryRow(`SELECT monitor FROM services WHERE name = 'smart'`).Scan(&monitor)
	if n != 15 || monitor != 1 {
		t.Fatalf("services %d, smart monitor %d; want 15 and 1", n, monitor)
	}
}

func TestStoreServiceStatusText(t *testing.T) {
	data, err := os.ReadFile("../parser/testdata/monit-6.1.0-every-status2.xml")
	if err != nil {
		t.Fatal(err)
	}
	st, err := parser.ParseMonitXML(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.Services {
		st.Services[i].StatusText = alert.StatusText(&st.Services[i]) // as the collector does
	}
	d, err := InitDB(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := StoreMonitStatus(d, st); err != nil {
		t.Fatal(err)
	}
	var text, ok sql.NullString
	d.QueryRow(`SELECT status_text FROM services WHERE name = 'inotify'`).Scan(&text)
	d.QueryRow(`SELECT status_text FROM services WHERE name = 'sshd'`).Scan(&ok)
	if !strings.HasPrefix(text.String, "Status failed; exit status 1: WARNING: inotify") {
		t.Errorf("inotify status_text = %q", text.String)
	}
	if ok.String != "" {
		t.Errorf("sshd status_text = %q, want empty", ok.String)
	}
}
