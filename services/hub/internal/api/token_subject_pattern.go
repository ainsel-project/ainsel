package api

import (
	"errors"
	"path"
	"strings"
)

// subjectPattern is a parsed match= or group= pattern over the opaque token
// subject (issues #417, #418). The hub does not know what the subject's
// segments mean — an owner, a repository, a project — it only splits the
// string on "/" and matches segment by segment, so a caller that knows its
// domain maps the buckets back to its own names.
//
// Segment syntax:
//   - "**" matches zero or more whole segments;
//   - "{}" matches exactly one segment and captures it (group= only);
//   - anything else is a path.Match pattern over one segment, so "*" matches
//     within a segment and never crosses a "/".
type subjectPattern struct {
	segs []string
}

const (
	subjectPatternCapture = "{}"
	subjectPatternDeep    = "**"
)

var (
	errSubjectPatternCapture   = errors.New("pattern must contain exactly one {} segment")
	errSubjectPatternNoCapture = errors.New("pattern must not contain a {} segment")
)

// parseSubjectPattern validates p. capture says whether the pattern is a
// group= pattern, which needs exactly one "{}" segment, or a match= filter,
// which must have none.
func parseSubjectPattern(p string, capture bool) (subjectPattern, error) {
	segs := strings.Split(p, "/")
	captures := 0
	for _, seg := range segs {
		switch {
		case seg == subjectPatternCapture:
			captures++
		case seg == subjectPatternDeep:
		case strings.Contains(seg, "**"):
			return subjectPattern{}, errors.New(`"**" must be a whole segment`)
		case strings.ContainsAny(seg, "{}"):
			return subjectPattern{}, errors.New(`"{}" must be a whole segment`)
		default:
			if _, err := path.Match(seg, ""); err != nil {
				return subjectPattern{}, err
			}
		}
	}
	if capture && captures != 1 {
		return subjectPattern{}, errSubjectPatternCapture
	}
	if !capture && captures != 0 {
		return subjectPattern{}, errSubjectPatternNoCapture
	}
	return subjectPattern{segs: segs}, nil
}

// match reports whether subject matches the pattern and, for a group=
// pattern, returns the segment the "{}" captured. The empty subject — a row
// the runner reported no subject for — is one empty segment, so "{}/**"
// buckets it under "" and readers render that bucket as unknown.
func (p subjectPattern) match(subject string) (string, bool) {
	return matchSubjectSegs(p.segs, strings.Split(subject, "/"))
}

func matchSubjectSegs(pat, subj []string) (string, bool) {
	if len(pat) == 0 {
		return "", len(subj) == 0
	}
	switch pat[0] {
	case subjectPatternDeep:
		for i := 0; i <= len(subj); i++ {
			if c, ok := matchSubjectSegs(pat[1:], subj[i:]); ok {
				return c, true
			}
		}
		return "", false
	case subjectPatternCapture:
		if len(subj) == 0 {
			return "", false
		}
		if _, ok := matchSubjectSegs(pat[1:], subj[1:]); ok {
			return subj[0], true
		}
		return "", false
	default:
		if len(subj) == 0 {
			return "", false
		}
		if ok, _ := path.Match(pat[0], subj[0]); !ok {
			return "", false
		}
		return matchSubjectSegs(pat[1:], subj[1:])
	}
}
