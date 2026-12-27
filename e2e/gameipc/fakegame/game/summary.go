package game

import "math/bits"

// summary counts the calls and their times for the command `summary`.
type summary struct {
	kinds, results, lost               map[string]int64
	answered, unanswered, misfits      int64
	lock1, lock2, answer, whole, holds spread
}

func newSummary() *summary {
	return &summary{kinds: map[string]int64{}, results: map[string]int64{}, lost: map[string]int64{}}
}

func (s *summary) add(c *CallRecord) {
	s.kinds[c.Kind]++
	switch {
	case c.Result == nil:
		s.results["none"]++
	case c.Word != "":
		s.results[c.Word]++
	case c.ErrorNumber != nil:
		s.results["library_error"]++
	case *c.Result == "":
		s.results["empty"]++
	default:
		s.results["other"]++
	}
	if c.Lost != "" {
		s.lost[c.Lost]++
	}
	if c.Lock1 != nil {
		s.lock1.add(c.Lock1.WaitNS)
	}
	if c.Lock2 != nil {
		s.lock2.add(c.Lock2.WaitNS)
	}
	if c.Answer != nil {
		s.answer.add(c.Answer.WaitNS)
		if c.Answer.Signalled {
			s.answered++
		} else {
			s.unanswered++
		}
	}
	if c.Fits != nil && !*c.Fits {
		s.misfits++
	}
	for _, h := range c.Holds {
		if h.EndNS != nil {
			s.holds.add(*h.EndNS - h.BeginNS)
		}
	}
	s.whole.add(c.WholeNS)
}

// SummaryRecord answers `summary`: counts, longest and middle times since the
// start.
type SummaryRecord struct {
	T          string           `json:"t"`
	AtNS       int64            `json:"at_ns"`
	Calls      int64            `json:"calls"`
	Kinds      map[string]int64 `json:"kinds"`
	Results    map[string]int64 `json:"results"`
	Lost       map[string]int64 `json:"lost"`
	Answered   int64            `json:"answered"`
	Unanswered int64            `json:"unanswered"`
	Misfits    int64            `json:"misfits"`
	Lock1      TimesRecord      `json:"lock_1"`
	Lock2      TimesRecord      `json:"lock_2"`
	Answer     TimesRecord      `json:"answer_wait"`
	Whole      TimesRecord      `json:"whole"`
	Holds      TimesRecord      `json:"holds"`
}

// TimesRecord describes many times. MiddleNS is at most one part in 64 too
// large.
type TimesRecord struct {
	Count     int64 `json:"count"`
	LongestNS int64 `json:"longest_ns"`
	MiddleNS  int64 `json:"middle_ns"`
}

func copied(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *summary) record(calls, now int64) *SummaryRecord {
	return &SummaryRecord{
		T: "summary", AtNS: now, Calls: calls,
		Kinds: copied(s.kinds), Results: copied(s.results), Lost: copied(s.lost),
		Answered: s.answered, Unanswered: s.unanswered, Misfits: s.misfits,
		Lock1: s.lock1.record(), Lock2: s.lock2.record(), Answer: s.answer.record(),
		Whole: s.whole.record(), Holds: s.holds.record(),
	}
}

// spread keeps how often each size of a time came, not every single time, so an
// hour of calls doesn't fill the memory. A bucket is one part in 64 wide.
type spread struct {
	count, longest int64
	buckets        [64 * 64]int64
}

const fine = 6 // bits that a bucket keeps behind the first one

func bucket(ns int64) int {
	if ns < 0 {
		ns = 0
	}
	u := uint64(ns)
	length := bits.Len64(u)
	if length <= fine+1 {
		return int(u) // #nosec G115 -- below 128
	}
	shift := length - fine - 1
	return shift<<fine + int(u>>shift) // #nosec G115 -- below 128 after the shift
}

// top is the largest time in a bucket.
func top(b int) int64 {
	if b < 2<<fine {
		return int64(b)
	}
	shift := b>>fine - 1
	return int64(b-shift<<fine+1)<<shift - 1
}

func (s *spread) add(ns int64) {
	s.count++
	s.longest = max(s.longest, ns)
	s.buckets[bucket(ns)]++
}

func (s *spread) record() TimesRecord {
	r := TimesRecord{Count: s.count, LongestNS: s.longest}
	left := (s.count + 1) / 2
	for b, n := range s.buckets {
		if left -= n; left <= 0 && n > 0 {
			r.MiddleNS = min(top(b), s.longest)
			break
		}
	}
	return r
}
