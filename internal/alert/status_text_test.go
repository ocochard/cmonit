package alert

import (
	"os"
	"testing"

	"github.com/ocochard/cmonit/internal/parser"
)

func TestStatusText(t *testing.T) {
	data, err := os.ReadFile("../parser/testdata/monit-6.1.0-every-status2.xml")
	if err != nil {
		t.Fatal(err)
	}
	st, err := parser.ParseMonitXML(data)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for i := range st.Services {
		got[st.Services[i].Name] = StatusText(&st.Services[i])
	}

	// A failing program check: specific test, exit status and first output line.
	want := "Status failed; exit status 1: WARNING: inotify watches 544076/1000000 (54%) - jellyfin leaking, plan a restart"
	if got["inotify"] != want {
		t.Errorf("inotify = %q, want %q", got["inotify"], want)
	}
	if got["smart"] != "" || got["sshd"] != "" {
		t.Errorf("healthy services must have no text: smart %q sshd %q", got["smart"], got["sshd"])
	}

	// A "changed" event is not a failure.
	svc := &parser.Service{Status: 0x8, StatusHint: 0x8, Monitor: 1, Events: []parser.ServiceEvent{{ID: 48, State: 2}}}
	if s := StatusText(svc); s != "Timestamp changed" {
		t.Errorf("changed = %q", s)
	}

	// Agents without <errors> (Monit 6.0): fall back to the legacy text.
	if s := StatusText(&parser.Service{Status: 0x200000, Monitor: 1}); s != "" {
		t.Errorf("no events = %q, want empty", s)
	}
}
