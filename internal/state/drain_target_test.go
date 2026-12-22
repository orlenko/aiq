package state

import (
	"errors"
	"testing"
	"time"
)

func TestRequestDrainTargetRejectsChangedIdentityBeforePreparation(t *testing.T) {
	for _, field := range []string{"id", "start", "pid", "host", "account", "workspace", "pane", "mode", "depth", "missing"} {
		t.Run(field, func(t *testing.T) {
			st := openTemp(t)
			lease := Lease{ID: 7, StartedAt: 123, PID: 2468, Hostname: "fixture-host", AccountID: "codex/fixture", Workspace: "/invented/work", Pane: "%17", Mode: ModeLong}
			if _, err := st.AddLease(lease); err != nil {
				t.Fatal(err)
			}
			target, err := st.GetLeaseTarget(7)
			if err != nil {
				t.Fatal(err)
			}
			switch field {
			case "id":
				target.ID++
			case "start":
				target.StartedAt++
			case "pid":
				target.PID++
			case "host":
				target.Hostname = "other-host"
			case "account":
				target.AccountID = "codex/other"
			case "workspace":
				target.Workspace = "/invented/other"
			case "pane":
				target.Pane = "herdr:fixture@2"
			case "mode":
				target.Mode = ModeWorker
			case "depth":
				_, err = st.db.Exec("UPDATE leases SET depth=1 WHERE id=7")
			case "missing":
				err = st.ReleaseLease(7)
			}
			if err != nil {
				t.Fatal(err)
			}
			called := false
			matched, _ := st.RequestDrainTarget(target, time.Unix(500, 0), func() error { called = true; return nil })
			if matched || called {
				t.Fatal("changed lease retired its note", matched, called)
			}
			if field != "missing" {
				got, err := st.GetLease(7)
				if err != nil || got.Drain != "" || got.DrainManual {
					t.Fatal("mismatch changed drain", got, err)
				}
			}
		})
	}
}

func TestRequestDrainTargetPublishesOnlyAfterPreparationAndRollsBackFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "rollback"}[fail], func(t *testing.T) {
			st := openTemp(t)
			if _, err := st.AddLease(Lease{ID: 7, StartedAt: 123, PID: 2468, Hostname: "fixture-host", AccountID: "codex/fixture", Workspace: "/invented/work", Pane: "%17", Mode: ModeLong}); err != nil {
				t.Fatal(err)
			}
			target, err := st.GetLeaseTarget(7)
			if err != nil {
				t.Fatal(err)
			}
			var filename string
			if err := st.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&filename); err != nil {
				t.Fatal(err)
			}
			reader, err := OpenReadOnly(filename)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			calls := 0
			matched, err := st.RequestDrainTarget(target, time.Unix(500, 0), func() error {
				calls++
				got, err := reader.GetLease(7)
				if err != nil || got.Drain != "" {
					t.Fatal("drain visible before note retirement", got, err)
				}
				if fail {
					return errors.New("invented note changed")
				}
				return nil
			})
			if calls != 1 || matched == fail || (err != nil) != fail {
				t.Fatal("transaction result", calls, matched, err)
			}
			got, err := reader.GetLease(7)
			if err != nil {
				t.Fatal(err)
			}
			if fail {
				if got.Drain != "" || got.DrainManual {
					t.Fatal("failed preparation persisted drain", got)
				}
			} else if got.Drain != DrainRequested || !got.DrainManual || got.DrainAt != 500 {
				t.Fatal("successful request lost state", got)
			}
		})
	}
}

func TestSwitchClaimsOnlyOneLeaseAndTurn(t *testing.T) {
	st := openTemp(t)
	l := Lease{ID: 7, StartedAt: 123, PID: 42, Hostname: "fixture", AccountID: "codex/one", Mode: ModeLong, Workspace: "/invented", Pane: "%8"}
	if _, err := st.AddLease(l); err != nil {
		t.Fatal(err)
	}
	target, err := st.GetLeaseTarget(l.ID)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	retire := func() error { calls++; return nil }
	now := time.Now()
	stale := target
	stale.PID++
	if ok, err := st.RequestSwitchTarget(stale, "claude", now, retire); ok || err != nil {
		t.Fatalf("accepted stale request: %v", err)
	}
	if ok, err := st.RequestSwitchTarget(target, "claude", now, retire); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RequestSwitchTarget(target, "agy", now, retire); ok || err != nil {
		t.Fatalf("replaced pending switch: %v", err)
	}
	if ok, err := st.RequestDrainTarget(target, now, retire); ok || err != nil || calls != 1 {
		t.Fatalf("conflicting drain retired a note: %d %v", calls, err)
	}
	l, err = st.GetLease(l.ID)
	if err != nil || l.SwitchTo != "claude" || l.Drain != DrainSwitch {
		t.Fatalf("%+v %v", l, err)
	}
	if err := st.MarkTurn(l.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkTurn(l.ID, true, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AdvanceSwitch(l, DrainRequested, now); ok || err != nil {
		t.Fatalf("prompt raced a turn: %v", err)
	}
	if l, err = st.GetLease(l.ID); err != nil || !l.InTurn() {
		t.Fatalf("same-second turn missed: %+v %v", l, err)
	}
}
