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
	NA          bool
	Comment     string
	UpdatedAt   time.Time
	UpdatedBy   int64
}

type Rating struct {
	ScoreResult

	ID                   int64
	DomainID             int64
	ScorecardID          int32
	SnapshotID           int64
	InteractionType      InteractionType
	InteractionID        uuid.UUID
	InteractionParentID  uuid.UUID
	InteractionCreatedAt time.Time
	RatedUserID          int64
	Comment              string
	Answers              []Answer
	CreatedAt            time.Time
	CreatedBy            int64
	UpdatedAt            time.Time
	UpdatedBy            int64
}

var ErrInteractionType = invalidRating("interaction_type", "interaction type is not supported")

// ParentID is the root call of a call leg; a chat has none.
type InteractionOwner struct {
	UserID    int64
	ParentID  uuid.UUID
	CreatedAt time.Time
}

type ScoreResult struct {
	ScoreRequired  float64
	ScoreOptional  float64
	SelectYesCount int
	CriticalCount  int
}

func invalidRating(reason, msg string) error {
	return errors.InvalidArgument(msg, errors.WithID("audit.rating."+reason))
}

// Score checks the answers and returns the required and optional scores as a percent of their weighted maximum.
// N/A and unanswered optional criteria stay out of both the sum and the maximum; a negative result becomes 0.
// When the maximum is 0, the raw weighted sum is returned. A critical criterion answered "yes" zeroes both scores.
func Score(form *Scorecard, answers []Answer) (ScoreResult, error) {
	byID := make(map[uuid.UUID]Answer, len(answers))

	criteria := form.Criteria()

	known := make(map[uuid.UUID]bool, len(criteria))
	for _, c := range criteria {
		known[c.ID] = true
	}

	for _, a := range answers {
		if !known[a.CriterionID] {
			return ScoreResult{}, invalidRating("answer_unknown", "unknown criterion "+a.CriterionID.String())
		}

		if _, dup := byID[a.CriterionID]; dup {
			return ScoreResult{}, invalidRating("answer_duplicate", "duplicate answer for criterion "+a.CriterionID.String())
		}

		byID[a.CriterionID] = a
	}

	var (
		res            ScoreResult
		sumReq, sumOpt float64
		maxReq, maxOpt float64
	)

	for _, c := range criteria {
		a, answered := byID[c.ID]

		if answered && a.NA {
			if !c.AllowNA {
				return ScoreResult{}, invalidRating("na_not_allowed", "criterion "+c.ID.String()+" does not allow N/A")
			}

			if a.Score != nil {
				return ScoreResult{}, invalidRating("na_with_score", "N/A answer must not carry a score")
			}

			continue
		}

		if answered && a.Score == nil {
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

		if c.Type != CriterionTypeYes {
			if c.Required {
				maxReq += c.MaxScore()
			} else {
				maxOpt += c.MaxScore()
			}
		}

		s := *a.Score
		if err := c.validAnswer(s); err != nil {
			return ScoreResult{}, err
		}

		if c.commentRequired(s) && strings.TrimSpace(a.Comment) == "" {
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
			sumReq += float64(s) * c.Weight
		} else {
			sumOpt += float64(s) * c.Weight
		}
	}

	if res.CriticalCount > 0 {
		return res, nil
	}

	res.ScoreRequired = percent(sumReq, maxReq)
	res.ScoreOptional = percent(sumOpt, maxOpt)

	return res, nil
}

func percent(sum, maxSum float64) float64 {
	if maxSum == 0 {
		return sum
	}

	return math.Max(0, sum*100/maxSum)
}

func (c *Criterion) validAnswer(s float32) error {
	bad := invalidRating("answer_invalid", fmt.Sprintf("invalid answer %v for criterion %s", s, c.ID))

	if math.IsNaN(float64(s)) {
		return bad
	}

	switch c.Type {
	case CriterionTypeScore:
		if s < float32(c.Min) || s > float32(c.Max) {
			return bad
		}
	case CriterionTypeChoice:
		for _, o := range c.Options {
			if o.Score == s {
				return nil
			}
		}

		return bad
	case CriterionTypeYes:
		if s != 0 && s != 1 {
			return bad
		}
	default:
		return bad
	}

	return nil
}

func (c *Criterion) commentRequired(s float32) bool {
	switch c.Type {
	case CriterionTypeScore:
		return c.CommentRequired && c.CommentThreshold != nil && s <= float32(*c.CommentThreshold)
	case CriterionTypeChoice:
		for _, o := range c.Options {
			if o.Score == s && o.CommentRequired {
				return true
			}
		}
	case CriterionTypeYes:
		return c.CommentRequired && s == 1
	}

	return false
}

const (
	MaskRatingAnswers = "answers"
	MaskRatingComment = "comment"
)

var MaskRatingAll = []string{MaskRatingAnswers, MaskRatingComment}

func (r *Rating) Merge(in *Rating, mask []string, user int64, now time.Time) {
	for _, name := range mask {
		switch name {
		case MaskRatingComment:
			r.Comment = in.Comment
		case MaskRatingAnswers:
			r.Answers = mergeAnswers(r.Answers, in.Answers, user, now)
		}
	}
}

func mergeAnswers(old, in []Answer, user int64, now time.Time) []Answer {
	prev := make(map[uuid.UUID]Answer, len(old))
	for _, a := range old {
		prev[a.CriterionID] = a
	}

	out := make([]Answer, 0, len(in))

	for _, a := range in {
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
	sameScore := a.Score == nil && b.Score == nil || a.Score != nil && b.Score != nil && *a.Score == *b.Score

	return sameScore && a.NA == b.NA && a.Comment == b.Comment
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
	Types          []InteractionType
	InteractionIDs []uuid.UUID
	ScorecardIDs   []int64
	RatedUserIDs   []int64
	CreatedAtFrom  time.Time
	CreatedAtTo    time.Time
}
