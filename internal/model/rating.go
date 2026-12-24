package model

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

type Answer struct {
	CriterionID uuid.UUID
	Score       *float32
	OptionID    uuid.UUID
	Yes         *bool
	NA          bool
	Comment     string
	UpdatedAt   time.Time
	UpdatedBy   int64
}

func (a Answer) hasValue() bool {
	return a.Score != nil || a.OptionID != uuid.Nil || a.Yes != nil
}

type Rating struct {
	ScoreResult

	ID            int64
	DomainID      int64
	ScorecardID   int32
	SnapshotID    int64
	InteractionID string
	RatedUserID   int64
	Comment       string
	Answers       []Answer
	CreatedAt     time.Time
	CreatedBy     int64
	UpdatedAt     time.Time
	UpdatedBy     int64
}

// ScoreUnit uses the numbers of the API enum.
type ScoreUnit int16

const (
	ScoreUnitUnspecified ScoreUnit = 0
	ScoreUnitPercent     ScoreUnit = 1
	ScoreUnitPoints      ScoreUnit = 2
)

// ScoreResult holds a nil score and unit 0 when no criterion of that kind counts.
type ScoreResult struct {
	ScoreRequired     *float64
	ScoreRequiredUnit ScoreUnit
	ScoreOptional     *float64
	ScoreOptionalUnit ScoreUnit
	SelectYesCount    int
	CriticalCount     int
}

func invalidRating(reason, msg string) error {
	return errors.InvalidArgument(msg, errors.WithID("audit.rating."+reason))
}

// Score checks the answers and returns the required and optional scores as a percent of their weighted maximum.
// N/A and unanswered optional criteria stay out of both the sum and the maximum; a negative percent becomes 0.
// When the maximum is 0 or below, the raw weighted sum is returned in points. A critical "yes" zeroes both scores.
// A kind with no counted criterion keeps a nil score and an unspecified unit.
func Score(form *Scorecard, answers []Answer) (ScoreResult, error) {
	criteria := form.Criteria()

	known := make(map[uuid.UUID]bool, len(criteria))
	for _, c := range criteria {
		known[c.ID] = true
	}

	byID := make(map[uuid.UUID]int, len(answers))

	for i, a := range answers {
		if !known[a.CriterionID] {
			return ScoreResult{}, invalidRating("answer_unknown", "unknown criterion "+a.CriterionID.String())
		}

		if _, dup := byID[a.CriterionID]; dup {
			return ScoreResult{}, invalidRating("answer_duplicate", "duplicate answer for criterion "+a.CriterionID.String())
		}

		byID[a.CriterionID] = i
	}

	var (
		res            ScoreResult
		sumReq, sumOpt float64
		maxReq, maxOpt float64
		hasReq, hasOpt bool
	)

	for _, c := range criteria {
		i, answered := byID[c.ID]

		var a *Answer
		if answered {
			a = &answers[i]
		}

		if answered && a.NA {
			if !c.AllowNA {
				return ScoreResult{}, invalidRating("na_not_allowed", "criterion "+c.ID.String()+" does not allow N/A")
			}

			continue
		}

		if answered && !a.hasValue() {
			if strings.TrimSpace(a.Comment) != "" {
				return ScoreResult{}, invalidRating("comment_without_answer", "criterion "+c.ID.String()+" has a comment but no answer")
			}

			answered = false
		}

		if !answered && c.Required {
			return ScoreResult{}, invalidRating("required", "answer is required for criterion "+c.ID.String())
		}

		if !answered {
			continue
		}

		s, commentRequired, err := c.answerScore(a)
		if err != nil {
			return ScoreResult{}, err
		}

		a.Score = &s

		if commentRequired && strings.TrimSpace(a.Comment) == "" {
			return ScoreResult{}, invalidRating("comment_required", "comment is required for criterion "+c.ID.String())
		}

		if c.Type == CriterionTypeYes {
			if s == 1 {
				res.SelectYesCount++

				if c.Critical {
					res.CriticalCount++
				}
			}

			continue
		}

		if c.Required {
			maxReq += c.MaxScore()
			sumReq += float64(s) * c.Weight
			hasReq = true
		} else {
			maxOpt += c.MaxScore()
			sumOpt += float64(s) * c.Weight
			hasOpt = true
		}
	}

	if hasReq {
		v, unit := percent(sumReq, maxReq)
		res.ScoreRequired, res.ScoreRequiredUnit = &v, unit
	}

	if hasOpt {
		v, unit := percent(sumOpt, maxOpt)
		res.ScoreOptional, res.ScoreOptionalUnit = &v, unit
	}

	if res.CriticalCount > 0 {
		if res.ScoreRequired != nil {
			*res.ScoreRequired, res.ScoreRequiredUnit = 0, ScoreUnitPercent
		}

		if res.ScoreOptional != nil {
			*res.ScoreOptional, res.ScoreOptionalUnit = 0, ScoreUnitPercent
		}
	}

	return res, nil
}

func percent(sum, maxSum float64) (float64, ScoreUnit) {
	if maxSum <= 0 {
		return sum, ScoreUnitPoints
	}

	return math.Max(0, sum*100/maxSum), ScoreUnitPercent
}

func (c *Criterion) answerScore(a *Answer) (float32, bool, error) {
	kind := invalidRating("answer_kind", "answer kind does not match the type of criterion "+c.ID.String())
	bad := invalidRating("answer_invalid", "invalid answer for criterion "+c.ID.String())

	switch c.Type {
	case CriterionTypeScore:
		if a.Score == nil || a.OptionID != uuid.Nil || a.Yes != nil {
			return 0, false, kind
		}

		s := *a.Score
		if math.IsNaN(float64(s)) || s < float32(c.Min) || s > float32(c.Max) {
			return 0, false, invalidRating("answer_invalid", fmt.Sprintf("invalid answer %v for criterion %s", s, c.ID))
		}

		return s, c.CommentRequired && c.CommentThreshold != nil && s <= float32(*c.CommentThreshold), nil
	case CriterionTypeChoice:
		if a.OptionID == uuid.Nil || a.Score != nil || a.Yes != nil {
			return 0, false, kind
		}

		for _, o := range c.Options {
			if o.ID == a.OptionID {
				return o.Score, o.CommentRequired, nil
			}
		}

		return 0, false, bad
	case CriterionTypeYes:
		if a.Yes == nil || a.Score != nil || a.OptionID != uuid.Nil {
			return 0, false, kind
		}

		if *a.Yes {
			return 1, c.CommentRequired, nil
		}

		return 0, false, nil
	default:
		return 0, false, bad
	}
}

const (
	MaskRatingAnswers = "answers"
	MaskRatingComment = "comment"
	// Immutable: Merge ignores the stored value and refuses another one.
	MaskRatingScorecard   = "scorecard"
	MaskRatingInteraction = "interaction_id"
)

// MaskRatingAll is every field an update can change.
var MaskRatingAll = []string{MaskRatingAnswers, MaskRatingComment}

func (r *Rating) Merge(in *Rating, mask []string, user int64, now time.Time) error {
	for _, name := range mask {
		switch name {
		case MaskRatingScorecard:
			if in.ScorecardID != r.ScorecardID {
				return errImmutable(name)
			}
		case MaskRatingInteraction:
			if in.InteractionID != r.InteractionID {
				return errImmutable(name)
			}
		case MaskRatingComment:
			r.Comment = in.Comment
		case MaskRatingAnswers:
			r.Answers = mergeAnswers(r.Answers, in.Answers, user, now)
		}
	}

	return nil
}

func errImmutable(field string) error {
	return errors.InvalidArgument(field+" cannot be changed",
		errors.WithID("audit.rating.mask_immutable"), errors.WithValue("field", field))
}

func mergeAnswers(old, in []Answer, user int64, now time.Time) []Answer {
	prev := make(map[uuid.UUID]Answer, len(old))
	for _, a := range old {
		prev[a.CriterionID] = a
	}

	out := make([]Answer, 0, len(in))

	for _, a := range in {
		if !a.NA && !a.hasValue() && strings.TrimSpace(a.Comment) == "" {
			continue
		}

		if p, ok := prev[a.CriterionID]; ok && p.SameAs(a) {
			a.UpdatedAt, a.UpdatedBy = p.UpdatedAt, p.UpdatedBy
		} else {
			a.UpdatedAt, a.UpdatedBy = now, user
		}

		out = append(out, a)
	}

	return out
}

func SameAnswers(a, b []Answer) bool {
	if len(a) != len(b) {
		return false
	}

	byID := make(map[uuid.UUID]Answer, len(a))
	for _, x := range a {
		byID[x.CriterionID] = x
	}

	for _, y := range b {
		x, ok := byID[y.CriterionID]
		if !ok || !x.SameAs(y) {
			return false
		}

		delete(byID, y.CriterionID) // a repeated id is a change, so Score rejects it
	}

	return true
}

func (a Answer) SameAs(b Answer) bool {
	same := a.OptionID == b.OptionID && samePtr(a.Yes, b.Yes) && a.NA == b.NA && a.Comment == b.Comment
	if a.OptionID == uuid.Nil && a.Yes == nil {
		same = same && samePtr(a.Score, b.Score)
	}

	return same
}

func samePtr[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

type RatingView struct {
	Rating

	Scorecard      Lookup
	Creator        *Lookup
	Updater        *Lookup
	RatedUser      *Lookup
	AnswerUpdaters map[int64]*Lookup
	Snapshot       *Scorecard
}

// RatingSearch selects a page of ratings; zero values disable a filter.
type RatingSearch struct {
	Page           int
	Size           int
	Sort           string
	Fields         []string
	Q              string
	IDs            []int64
	InteractionIDs []string
	ScorecardIDs   []int64
	RatedUserIDs   []int64
	// CreatedAtFrom is inclusive and CreatedAtTo exclusive.
	CreatedAtFrom time.Time
	CreatedAtTo   time.Time
}
