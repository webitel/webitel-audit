package postgres

import (
	"context"
	stderrors "errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-audit/internal/model"
)

// imOperatorIssuer is the issuer of the IM contacts of Webitel users; their subject is the user id.
const imOperatorIssuer = "webitel"

// A call leg can be rated only when it is an operator leg of its root call.
func (s *RatingStore) CallOwner(ctx context.Context, domainID int64, callID uuid.UUID) (model.InteractionOwner, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return model.InteractionOwner{}, ParseError(err)
	}

	var (
		out       model.InteractionOwner
		userID    *int64
		createdAt *time.Time
	)

	// A leg the call was transferred to starts when its operator answered, the first leg with the parent call.
	err = db.QueryRow(ctx, `SELECT a.user_id, r.id,
			CASE WHEN c.user_id NOTNULL OR q.type = 2 THEN c.created_at ELSE p.created_at END
		FROM call_center.cc_calls_history c
			LEFT JOIN call_center.cc_queue q ON q.id = c.queue_id
			LEFT JOIN call_center.cc_calls_history p ON p.id = c.bridged_id
			CROSS JOIN LATERAL call_center.cc_call_root(c.id, c.created_at) r
			LEFT JOIN LATERAL (SELECT e.user_id FROM call_center.cc_call_evaluation_agents(r.id, r.created_at) e
				WHERE e.call_id = c.id) a ON true
		WHERE c.id = $1 AND c.domain_id = $2`, callID, domainID).Scan(&userID, &out.ParentID, &createdAt)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return model.InteractionOwner{}, errRatingCallNotFound
		}

		return model.InteractionOwner{}, ParseError(err)
	}

	if userID == nil || createdAt == nil {
		return model.InteractionOwner{}, errRatingCallNotEvaluable
	}

	out.UserID, out.CreatedAt = *userID, *createdAt

	return out, nil
}

func (s *RatingStore) ChatOwner(ctx context.Context, domainID int64, periodID uuid.UUID) (model.InteractionOwner, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return model.InteractionOwner{}, ParseError(err)
	}

	var (
		out             model.InteractionOwner
		deletedAt       *time.Time
		isBot           bool
		issuer, subject string
	)

	err = db.QueryRow(ctx, `SELECT d.created_at, d.deleted_at, d.is_bot, c.issuer_id, c.subject_id
		FROM im_thread.thread_dialog d
			JOIN im_contact.contact c ON c.id = d.member_id AND c.domain_id = d.domain_id
		WHERE d.id = $1 AND d.domain_id = $2`, periodID, domainID).
		Scan(&out.CreatedAt, &deletedAt, &isBot, &issuer, &subject)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return model.InteractionOwner{}, errRatingChatNotFound
		}

		return model.InteractionOwner{}, ParseError(err)
	}

	switch {
	case deletedAt == nil:
		return model.InteractionOwner{}, errRatingChatActive
	case isBot:
		return model.InteractionOwner{}, errRatingChatBot
	case issuer != imOperatorIssuer:
		return model.InteractionOwner{}, errRatingChatNotOperator
	}

	if out.UserID, err = strconv.ParseInt(subject, 10, 64); err != nil || out.UserID <= 0 {
		return model.InteractionOwner{}, errRatingChatOperator
	}

	return out, nil
}
