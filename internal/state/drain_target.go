package state

import (
	"errors"
	"time"
)

// RequestDrainTarget admits a copied command against one unchanged primary
// lease. prepare runs only after the matching UPDATE holds SQLite's writer
// lock, before the request becomes visible. It must do bounded metadata work,
// never read/redact a note or wait on a process. A mismatch never calls it.
func (s *Store) RequestDrainTarget(target LeaseTarget, now time.Time, prepare func() error) (bool, error) {
	return s.requestMove(target, "", now, prepare)
}

// RequestSwitchTarget queues a single directed move. It cannot replace a
// drain already in progress, even if a hook races the command.
func (s *Store) RequestSwitchTarget(target LeaseTarget, provider string, now time.Time, prepare func() error) (bool, error) {
	if provider == "" {
		return false, errors.New("missing switch provider")
	}
	return s.requestMove(target, provider, now, prepare)
}

func (s *Store) requestMove(target LeaseTarget, provider string, now time.Time, prepare func() error) (bool, error) {
	if s == nil || s.db == nil || prepare == nil || target.ID <= 0 || target.StartedAt <= 0 || target.PID <= 0 || target.Hostname == "" || target.AccountID == "" || target.Workspace == "" || target.Mode != ModeLong {
		return false, errors.New("invalid drain target")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	phase := DrainRequested
	if provider != "" {
		phase = DrainSwitch
	}
	result, err := tx.Exec(`UPDATE leases SET drain=?,drain_at=?,drain_manual=1,switch_to=?
 WHERE COALESCE(switch_to,'')='' AND (?='' OR COALESCE(drain,'')='') AND id=? AND started_at=? AND pid=? AND COALESCE(hostname,'')=? AND COALESCE(account_id,'')=?
 AND COALESCE(mode,'')=? AND COALESCE(workspace,'')=? AND COALESCE(pane,'')=? AND COALESCE(depth,0)=0`,
		phase, now.Unix(), provider, provider, target.ID, target.StartedAt, target.PID, target.Hostname, target.AccountID, target.Mode, target.Workspace, target.Pane)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count == 0 {
		return false, nil
	}
	if count != 1 {
		return false, errors.New("ambiguous drain target")
	}
	if err := prepare(); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// AdvanceSwitch claims an idle prompt, or clears a failed request. A hook
// or a replaced lease invalidates the decision made from an older snapshot.
func (s *Store) AdvanceSwitch(l Lease, phase string, now time.Time) (bool, error) {
	if l.SwitchTo == "" {
		return false, errors.New("no switch pending")
	}
	res, err := s.ForLease(l, 0).leaseExec(`UPDATE leases SET drain=?,drain_at=?,
		switch_to=CASE WHEN ?='' THEN '' ELSE switch_to END,
		drain_manual=CASE WHEN ?='' THEN 0 ELSE 1 END
		WHERE switch_to=? AND drain=? AND drain_at=?
		AND COALESCE(turn_started_at,0)=? AND COALESCE(turn_ended_at,0)=? AND id=?`,
		l.ID, phase, now.Unix(), phase, phase, l.SwitchTo, l.Drain, l.DrainAt, l.TurnStartedAt, l.TurnEndedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
