-- +goose Up
CREATE TABLE audit.plan (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    domain_id             bigint NOT NULL REFERENCES directory.wbt_domain (dc) ON DELETE CASCADE,
    name                  text NOT NULL,
    description           text NULL,
    types                 smallint[] NOT NULL,
    priority              int NOT NULL DEFAULT 0,
    enabled               boolean NOT NULL DEFAULT false,
    enabled_at            timestamptz NULL,
    conditions            jsonb NOT NULL,
    volume_percent        smallint NOT NULL DEFAULT 100,
    due_in                interval NULL,
    scorecard_id          int NOT NULL,
    allow_other_scorecard boolean NOT NULL DEFAULT false,
    transcribe            boolean NOT NULL DEFAULT false,
    created_at            timestamptz NOT NULL DEFAULT now(),
    created_by            bigint NOT NULL,
    updated_at            timestamptz NOT NULL DEFAULT now(),
    updated_by            bigint NULL,
    CONSTRAINT plan_scorecard_fk FOREIGN KEY (scorecard_id, domain_id)
        REFERENCES audit.scorecard (id, domain_id),
    CONSTRAINT plan_domain_name_key UNIQUE (domain_id, name)
);

CREATE INDEX plan_scorecard_idx ON audit.plan (scorecard_id);

CREATE TABLE audit.plan_evaluator_user (
    plan_id   bigint NOT NULL REFERENCES audit.plan (id) ON DELETE CASCADE,
    user_id   bigint NOT NULL REFERENCES directory.wbt_user (id) ON DELETE CASCADE,
    domain_id bigint NOT NULL,
    PRIMARY KEY (plan_id, user_id)
);

CREATE INDEX plan_evaluator_user_user_idx ON audit.plan_evaluator_user (user_id);

CREATE TABLE audit.plan_evaluator_team (
    plan_id   bigint NOT NULL REFERENCES audit.plan (id) ON DELETE CASCADE,
    team_id   bigint NOT NULL REFERENCES call_center.cc_team (id) ON DELETE CASCADE,
    domain_id bigint NOT NULL,
    PRIMARY KEY (plan_id, team_id)
);

CREATE INDEX plan_evaluator_team_team_idx ON audit.plan_evaluator_team (team_id);

-- +goose Down
DROP TABLE audit.plan_evaluator_team;
DROP TABLE audit.plan_evaluator_user;
DROP TABLE audit.plan;
