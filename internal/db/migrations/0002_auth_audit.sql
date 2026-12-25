-- Single user: at most one row, id = 1.
CREATE TABLE app_user (
  id             int  PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  password_hash  text NOT NULL,
  totp_secret    text NOT NULL,
  totp_confirmed bool NOT NULL DEFAULT false,
  totp_last_step bigint NOT NULL DEFAULT 0, -- last accepted 30-second step, blocks code reuse
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER app_user_updated_at BEFORE UPDATE ON app_user FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE recovery_code (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  code_hash  text NOT NULL UNIQUE,
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Only a hash of the cookie token is stored. mfa_passed = false is a
-- half-finished login waiting for its TOTP code.
CREATE TABLE session (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  token_hash   bytea NOT NULL UNIQUE,
  mfa_passed   bool  NOT NULL DEFAULT false,
  trusted      bool  NOT NULL DEFAULT false,
  user_agent   text  NOT NULL DEFAULT '',
  ip           text  NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL
);
CREATE INDEX session_expires ON session (expires_at);

CREATE TABLE audit_log (
  id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at     timestamptz NOT NULL DEFAULT now(),
  event  text  NOT NULL,
  ip     text  NOT NULL DEFAULT '',
  detail jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_log_at ON audit_log (at DESC);
CREATE INDEX audit_log_event_at ON audit_log (event, at DESC);
