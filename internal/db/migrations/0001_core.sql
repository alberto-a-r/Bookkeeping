-- Core ledger tables. Money columns are bigint minor units; prices are numeric.
-- Enumerations are text + CHECK so modules can add values without new types.

CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END $$;

CREATE TABLE commodity (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  code       text NOT NULL UNIQUE,
  name       text NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('currency', 'index', 'fund', 'stock')),
  decimals   int  NOT NULL CHECK (decimals BETWEEN 0 AND 12),
  symbol     text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The unique index also serves "latest price on or before a date" (scanned backwards).
CREATE TABLE price (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  commodity_id bigint  NOT NULL REFERENCES commodity,
  quote_id     bigint  NOT NULL REFERENCES commodity,
  date         date    NOT NULL,
  value        numeric NOT NULL CHECK (value > 0),
  source       text    NOT NULL DEFAULT 'manual',
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (commodity_id, quote_id, date),
  CHECK (commodity_id <> quote_id)
);

CREATE TABLE account (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name           text   NOT NULL,
  parent_id      bigint REFERENCES account ON DELETE RESTRICT,
  type           text   NOT NULL CHECK (type IN ('asset', 'liability', 'income', 'expense', 'equity')),
  kind           text   NOT NULL CHECK (kind IN ('generic', 'checking', 'savings', 'cash', 'credit_card', 'fund', 'deposit', 'category')),
  commodity_id   bigint REFERENCES commodity,
  is_placeholder bool   NOT NULL DEFAULT false,
  institution    text,
  archived       bool   NOT NULL DEFAULT false,
  sort_order     int    NOT NULL DEFAULT 0,
  settings       jsonb  NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CHECK (is_placeholder OR commodity_id IS NOT NULL),
  CHECK (parent_id IS DISTINCT FROM id)
);
CREATE INDEX account_parent ON account (parent_id);

-- A child account must have its parent's type.
CREATE FUNCTION account_parent_type_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.parent_id IS NOT NULL AND
     (SELECT type FROM account WHERE id = NEW.parent_id) IS DISTINCT FROM NEW.type THEN
    RAISE EXCEPTION 'account % must have the same type as its parent', NEW.name;
  END IF;
  IF TG_OP = 'UPDATE' AND NEW.type <> OLD.type AND EXISTS (SELECT 1 FROM account WHERE parent_id = NEW.id) THEN
    RAISE EXCEPTION 'account % has children; its type cannot change', NEW.name;
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER account_parent_type BEFORE INSERT OR UPDATE ON account
  FOR EACH ROW EXECUTE FUNCTION account_parent_type_check();

CREATE TABLE payee (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tag (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL UNIQUE,
  color      text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE "transaction" (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  date        date   NOT NULL,
  payee_id    bigint REFERENCES payee,
  description text   NOT NULL DEFAULT '',
  notes       text   NOT NULL DEFAULT '',
  status      text   NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'cleared', 'reconciled')),
  import_hash text   UNIQUE,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX transaction_date ON "transaction" (date);

CREATE TABLE transaction_tag (
  transaction_id bigint NOT NULL REFERENCES "transaction" ON DELETE CASCADE,
  tag_id         bigint NOT NULL REFERENCES tag ON DELETE CASCADE,
  PRIMARY KEY (transaction_id, tag_id)
);

CREATE TABLE posting (
  id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  transaction_id        bigint NOT NULL REFERENCES "transaction" ON DELETE CASCADE,
  account_id            bigint NOT NULL REFERENCES account,
  amount                bigint NOT NULL,
  base_amount           bigint NOT NULL,
  original_amount       bigint,
  original_commodity_id bigint REFERENCES commodity,
  is_estimated          bool   NOT NULL DEFAULT false,
  memo                  text   NOT NULL DEFAULT '',
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  CHECK ((original_amount IS NULL) = (original_commodity_id IS NULL))
);
CREATE INDEX posting_account ON posting (account_id, transaction_id);
CREATE INDEX posting_transaction ON posting (transaction_id);

-- Placeholder accounts never receive postings.
CREATE FUNCTION posting_account_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF (SELECT is_placeholder FROM account WHERE id = NEW.account_id) THEN
    RAISE EXCEPTION 'account % is a placeholder and takes no postings', NEW.account_id;
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER posting_account BEFORE INSERT OR UPDATE ON posting
  FOR EACH ROW EXECUTE FUNCTION posting_account_check();

-- Checked at commit: every transaction has at least 2 postings whose base amounts sum to 0.
-- The core service already enforces this; the trigger is the last line of defence.
CREATE FUNCTION posting_balance_check() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  tid bigint;
  n   int;
  s   numeric;
BEGIN
  IF TG_OP = 'DELETE' THEN tid := OLD.transaction_id; ELSE tid := NEW.transaction_id; END IF;
  IF NOT EXISTS (SELECT 1 FROM "transaction" WHERE id = tid) THEN
    RETURN NULL; -- the whole transaction was deleted
  END IF;
  SELECT count(*), COALESCE(sum(base_amount), 0) INTO n, s FROM posting WHERE transaction_id = tid;
  IF n < 2 THEN
    RAISE EXCEPTION 'transaction % has % postings; at least 2 are required', tid, n;
  END IF;
  IF s <> 0 THEN
    RAISE EXCEPTION 'transaction % is unbalanced: base amounts sum to %', tid, s;
  END IF;
  RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER posting_balance AFTER INSERT OR UPDATE OR DELETE ON posting
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION posting_balance_check();

CREATE TABLE transaction_group (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  kind       text  NOT NULL CHECK (kind IN ('installments', 'refund', 'reimbursement', 'trip', 'other')),
  name       text  NOT NULL DEFAULT '',
  data       jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE group_membership (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  group_id       bigint NOT NULL REFERENCES transaction_group ON DELETE CASCADE,
  transaction_id bigint NOT NULL REFERENCES "transaction" ON DELETE CASCADE,
  position       int,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  UNIQUE (group_id, transaction_id)
);
CREATE INDEX group_membership_transaction ON group_membership (transaction_id);

CREATE TABLE transaction_template (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name         text   NOT NULL,
  payee_id     bigint REFERENCES payee,
  description  text   NOT NULL DEFAULT '',
  tag_ids      jsonb  NOT NULL DEFAULT '[]',
  use_count    int    NOT NULL DEFAULT 0,
  last_used_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE template_leg (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  template_id  bigint NOT NULL REFERENCES transaction_template ON DELETE CASCADE,
  account_id   bigint NOT NULL REFERENCES account,
  amount       bigint,
  commodity_id bigint REFERENCES commodity,
  position     int    NOT NULL DEFAULT 0,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);

-- App-wide settings (base currency, FX costs account, tolerances).
CREATE TABLE setting (
  key        text PRIMARY KEY,
  value      jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['commodity', 'price', 'account', 'payee', 'tag', 'transaction', 'posting',
                           'transaction_group', 'group_membership', 'transaction_template', 'template_leg', 'setting']
  LOOP
    EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION set_updated_at()',
                   t || '_updated_at', t);
  END LOOP;
END $$;
