-- Reimbursements: a shared expense records only your share as spending; the
-- rest is owed to you by each person until they pay it back.

-- The account that holds money owed to you.
ALTER TABLE account DROP CONSTRAINT account_kind_check;
ALTER TABLE account ADD CONSTRAINT account_kind_check
  CHECK (kind IN ('generic', 'checking', 'savings', 'cash', 'credit_card', 'fund', 'deposit', 'category', 'receivable'));

CREATE TABLE contact (
  id         bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text    NOT NULL CHECK (btrim(name) <> ''),
  aliases    jsonb   NOT NULL DEFAULT '[]', -- names as they appear on bank transfers
  archived   boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX contact_name ON contact (lower(name)) WHERE NOT archived;

-- One person's part of a shared expense. The expense is position 0 of a
-- transaction_group of kind reimbursement.
CREATE TABLE reimbursement_share (
  id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  group_id        bigint NOT NULL REFERENCES transaction_group ON DELETE CASCADE,
  contact_id      bigint NOT NULL REFERENCES contact,
  expected_amount bigint NOT NULL CHECK (expected_amount > 0), -- base currency minor units
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (group_id, contact_id)
);
CREATE INDEX reimbursement_share_contact ON reimbursement_share (contact_id);

-- What settled a share, and how much: a repayment transaction, or a
-- forgiven remainder (which moves back to the expense's category). Received,
-- forgiven, status and settled date are derived from these rows.
CREATE TABLE reimbursement_payment (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  share_id       bigint NOT NULL REFERENCES reimbursement_share ON DELETE CASCADE,
  transaction_id bigint NOT NULL REFERENCES "transaction" ON DELETE CASCADE,
  kind           text   NOT NULL CHECK (kind IN ('repayment', 'forgiven')),
  amount         bigint NOT NULL CHECK (amount > 0),
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX reimbursement_payment_share ON reimbursement_payment (share_id);
CREATE INDEX reimbursement_payment_transaction ON reimbursement_payment (transaction_id);

CREATE TRIGGER contact_updated_at BEFORE UPDATE ON contact FOR EACH ROW EXECUTE FUNCTION set_updated_at();
CREATE TRIGGER reimbursement_share_updated_at BEFORE UPDATE ON reimbursement_share FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Deleting a shared expense removes its reimbursement group and shares.
CREATE FUNCTION drop_orphan_reimbursement() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.position = 0 THEN
    DELETE FROM transaction_group WHERE id = OLD.group_id AND kind = 'reimbursement';
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER group_membership_drop_reimbursement AFTER DELETE ON group_membership
  FOR EACH ROW EXECUTE FUNCTION drop_orphan_reimbursement();

-- "Reimbursements owed" under the first asset root, unless one is set already.
DO $$
DECLARE root bigint; base bigint; acct bigint;
BEGIN
  IF EXISTS (SELECT 1 FROM setting WHERE key = 'reimbursements_account_id') THEN
    RETURN;
  END IF;
  SELECT id INTO root FROM account WHERE parent_id IS NULL AND type = 'asset' AND is_placeholder ORDER BY sort_order, id LIMIT 1;
  SELECT c.id INTO base FROM commodity c JOIN setting s ON s.key = 'base_currency' AND to_jsonb(c.code) = s.value;
  IF root IS NULL OR base IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO account (name, parent_id, type, kind, commodity_id, is_placeholder, sort_order)
  VALUES ('Reimbursements owed', root, 'asset', 'receivable', base, false,
          COALESCE((SELECT max(sort_order) + 1 FROM account WHERE parent_id = root), 1))
  RETURNING id INTO acct;
  INSERT INTO setting (key, value) VALUES ('reimbursements_account_id', to_jsonb(acct));
END $$;
