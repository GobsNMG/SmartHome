package events

import (
	"path/filepath"
	"testing"
)

func TestEventLogPersistenceQueryAndSubscribe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []Event
	l.Subscribe(func(e Event) { got = append(got, e) })

	e1 := l.Add(LevelInfo, "link", "opened", nil)
	e2 := l.Add(LevelAlert, "gas", "gas leak", map[string]any{"gas": 40})
	e3 := l.Add(LevelWarn, "sensor", "dht fault", nil)
	l.Close()

	if len(got) != 3 || e1.ID != 1 || e2.ID != 2 || e3.ID != 3 {
		t.Fatalf("ids/subs mismatch: %d %d %d subs=%d", e1.ID, e2.ID, e3.ID, len(got))
	}

	reopened, err := OpenEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	all := reopened.Query(0, 10, "", false)
	if len(all) != 3 || all[0].ID != 3 || all[2].ID != 1 {
		t.Fatalf("reopened order: %+v", all)
	}
	alerts := reopened.Query(0, 10, "", true)
	if len(alerts) != 1 || alerts[0].Kind != "gas" {
		t.Fatalf("alerts filter: %+v", alerts)
	}
	since := reopened.Query(1, 10, "", false)
	if len(since) != 2 || since[0].ID != 3 || since[1].ID != 2 {
		t.Fatalf("since filter: %+v", since)
	}
	e4 := reopened.Add(LevelInfo, "system", "restarted", nil)
	if e4.ID != 4 {
		t.Fatalf("expected ID 4 after reopen, got %d", e4.ID)
	}
}
