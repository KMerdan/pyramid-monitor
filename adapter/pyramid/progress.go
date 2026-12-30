package pyramid

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
)

// GitRevision identifies the checkout at observation time only. It is not
// evidence that a historical verdict applied to this exact commit.
type GitRevision struct{ BranchKey, Commit string }

func revisionOf(p publication) GitRevision {
	h := sha256.Sum256([]byte(p.head))
	return GitRevision{BranchKey: hex.EncodeToString(h[:]), Commit: p.commit}
}

// Gates and Passed are totals. The list of recorded gates can be shorter.
type Progress struct {
	Primary, Executable, Implemented, Verified, WithCriteria uint64
	Gates, Passed                                            uint64
}

type rawProgress struct {
	Primary, Executable, Implemented, Verified, Gates *uint64
	Passed                                            *uint64 `json:"passed_gates"`
}

func (s *rawProgress) validated(gates []Gate, omitted map[string]*uint64) *Progress {
	if s == nil || s.Primary == nil || s.Executable == nil || s.Implemented == nil || s.Verified == nil || s.Gates == nil || s.Passed == nil {
		return nil
	}
	var passed uint64
	for _, g := range gates {
		if g.Verification == "passed" {
			passed++
		}
	}
	if *s.Primary > 20000 || *s.Verified > *s.Primary || *s.Executable > *s.Primary || *s.Implemented > *s.Executable ||
		*s.Gates > *s.Executable || *s.Passed > *s.Gates {
		return nil
	}
	listed := uint64(len(gates))
	if more, short := omitted["gates"]; short {
		if more != nil {
			listed += *more
		} else {
			listed = max(listed, *s.Gates)
		}
		passed = max(passed, *s.Passed)
	}
	if *s.Gates != listed || *s.Passed != passed {
		return nil
	}
	return &Progress{Primary: *s.Primary, Executable: *s.Executable, Implemented: *s.Implemented, Verified: *s.Verified, Gates: *s.Gates, Passed: *s.Passed}
}

// Only the presence of criteria is projected. The runtime owns acceptance,
// evidence policy and gate decisions. Never interpret prose as verification.
func (r *Reader) criteria(view *Snapshot) error {
	var plan struct {
		ID       string `json:"plan_id"`
		Revision int
		Nodes    []struct {
			Selection, Kind string
			Criteria        []json.RawMessage `json:"acceptance_criteria"`
		}
	}
	if err := readJSON(filepath.Join(r.config.Root, ".pyramid", "plan.json"), maxFile, &plan); err != nil {
		return err
	}
	if plan.ID != view.Context.PlanID || plan.Revision != view.Context.PlanRevision {
		return ErrChanged
	}
	var primary, executable, declared uint64
	for _, n := range plan.Nodes {
		if n.Selection != "primary" {
			continue
		}
		primary++
		switch n.Kind {
		case "research", "contract", "implementation", "integration", "risk-control", "audit":
			executable++
			if len(n.Criteria) > 0 {
				declared++
			}
		}
	}
	if primary != view.Progress.Primary || executable != view.Progress.Executable {
		return ErrChanged
	}
	view.Progress.WithCriteria = declared
	return nil
}
