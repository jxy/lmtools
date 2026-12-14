package session

import (
	"errors"
	"fmt"
)

// Origin distinguishes a reference from a different session or message
// subsequently placed at the same numbers. Zero allows legacy records to
// take a first snapshot. A session root has no message revision.
type Origin struct {
	Identity string `json:"identity"`
	Revision string `json:"revision,omitempty"`
}

var ErrReplaced = errors.New("stored session or message was replaced")

func (s *Store) Origin(at Ref) (Origin, error) {
	info, err := s.Info(at.Session)
	if err != nil {
		return Origin{}, err
	}
	if info.Identity == "" {
		return Origin{}, fmt.Errorf("session %s has no identity", at.Session)
	}
	o := Origin{Identity: info.Identity}
	if at.Message != "" {
		m, err := s.Message(at)
		if err != nil {
			return Origin{}, err
		}
		o.Revision = m.Revision
	}
	return o, nil
}

func (s *Store) CheckOrigin(at Ref, want Origin) (Origin, error) {
	o, err := s.Origin(at)
	if err != nil {
		return Origin{}, err
	}
	if want != (Origin{}) && want != o {
		return Origin{}, fmt.Errorf("%s: %w", at, ErrReplaced)
	}
	return o, nil
}

// HistoryAt checks before and after the lock-free read. A continuation
// checks the same origin again under the writer lock before reserving IDs.
func (s *Store) HistoryAt(at Ref, want Origin) (History, Origin, error) {
	o, err := s.CheckOrigin(at, want)
	if err != nil {
		return History{}, Origin{}, err
	}
	h, err := s.History(at)
	if err != nil {
		return History{}, Origin{}, err
	}
	if _, err = s.CheckOrigin(at, o); err != nil {
		return History{}, Origin{}, err
	}
	if n := len(h.Messages); n > 0 && h.Messages[n-1].Revision != o.Revision {
		return History{}, Origin{}, ErrReplaced
	}
	return h, o, nil
}
