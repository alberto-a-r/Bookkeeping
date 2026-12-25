-- Starting data: currencies and a generic account tree to rename or extend.

INSERT INTO commodity (code, name, kind, decimals, symbol) VALUES
  ('CLP', 'Peso chileno',            'currency', 0, '$'),
  ('USD', 'US dollar',               'currency', 2, 'US$'),
  ('UF',  'Unidad de fomento',       'index',    4, 'UF'),
  ('EUR', 'Euro',                    'currency', 2, '€');

INSERT INTO setting (key, value) VALUES ('base_currency', '"CLP"');

CREATE FUNCTION pg_temp.seed_account(p_name text, p_parent text, p_type text, p_kind text,
                                     p_commodity text, p_placeholder bool, p_sort int)
RETURNS bigint LANGUAGE sql AS $$
  INSERT INTO account (name, parent_id, type, kind, commodity_id, is_placeholder, sort_order)
  VALUES (p_name,
          (SELECT id FROM account WHERE name = p_parent),
          p_type, p_kind,
          (SELECT id FROM commodity WHERE code = p_commodity),
          p_placeholder, p_sort)
  RETURNING id
$$;

SELECT pg_temp.seed_account('Assets',            NULL,          'asset',     'generic',     NULL,  true,  1);
SELECT pg_temp.seed_account('Checking',          'Assets',      'asset',     'checking',    'CLP', false, 1);
SELECT pg_temp.seed_account('Savings',           'Assets',      'asset',     'savings',     'CLP', false, 2);
SELECT pg_temp.seed_account('Cash',              'Assets',      'asset',     'cash',        'CLP', false, 3);

SELECT pg_temp.seed_account('Liabilities',       NULL,          'liability', 'generic',     NULL,  true,  2);
SELECT pg_temp.seed_account('Credit card',       'Liabilities', 'liability', 'credit_card', NULL,  true,  1);
SELECT pg_temp.seed_account('Credit card CLP',   'Credit card', 'liability', 'credit_card', 'CLP', false, 1);
SELECT pg_temp.seed_account('Credit card USD',   'Credit card', 'liability', 'credit_card', 'USD', false, 2);

SELECT pg_temp.seed_account('Income',            NULL,          'income',    'category',    NULL,  true,  3);
SELECT pg_temp.seed_account('Salary',            'Income',      'income',    'category',    'CLP', false, 1);
SELECT pg_temp.seed_account('Investment returns','Income',      'income',    'category',    'CLP', false, 2);
SELECT pg_temp.seed_account('Other income',      'Income',      'income',    'category',    'CLP', false, 3);

SELECT pg_temp.seed_account('Expenses',          NULL,          'expense',   'category',    NULL,  true,  4);
SELECT pg_temp.seed_account('Groceries',         'Expenses',    'expense',   'category',    'CLP', false, 1);
SELECT pg_temp.seed_account('Restaurants',       'Expenses',    'expense',   'category',    'CLP', false, 2);
SELECT pg_temp.seed_account('Transport',         'Expenses',    'expense',   'category',    'CLP', false, 3);
SELECT pg_temp.seed_account('Housing',           'Expenses',    'expense',   'category',    'CLP', false, 4);
SELECT pg_temp.seed_account('Utilities',         'Expenses',    'expense',   'category',    'CLP', false, 5);
SELECT pg_temp.seed_account('Health',            'Expenses',    'expense',   'category',    'CLP', false, 6);
SELECT pg_temp.seed_account('Subscriptions',     'Expenses',    'expense',   'category',    'CLP', false, 7);
SELECT pg_temp.seed_account('FX costs',          'Expenses',    'expense',   'category',    'CLP', false, 8);
SELECT pg_temp.seed_account('Other expenses',    'Expenses',    'expense',   'category',    'CLP', false, 9);

SELECT pg_temp.seed_account('Equity',            NULL,          'equity',    'generic',     NULL,  true,  5);
SELECT pg_temp.seed_account('Opening balances',  'Equity',      'equity',    'generic',     'CLP', false, 1);

-- The card's billing settings live on the placeholder and are inherited by both parts.
UPDATE account SET settings = '{"cutoff_day": null, "due_day": null, "pays_from_account_id": null}'
 WHERE name = 'Credit card';
UPDATE account SET settings = jsonb_set(settings, '{pays_from_account_id}', to_jsonb((SELECT id FROM account WHERE name = 'Checking')))
 WHERE name = 'Credit card';

INSERT INTO setting (key, value)
SELECT 'fx_costs_account_id', to_jsonb(id) FROM account WHERE name = 'FX costs';
