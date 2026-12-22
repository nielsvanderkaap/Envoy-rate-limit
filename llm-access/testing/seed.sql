-- Example configuration used by the local test setup. All limits are per calendar month.

-- chat-app lets its users (with the Gateway.User role) manage their own API keys;
-- batch-app doesn't.
insert into client_applications (id, name, self_service) values
    ('chat-app',  'Chat application', true),
    ('batch-app', 'Batch summariser', false);

-- The portal (portal/): its users manage their own API keys there, which count
-- against their bucket in gateway-portal.
insert into client_applications (id, name, self_service) values
    ('gateway-portal', 'Gateway portal', true);

-- Models that can be called. Migration 002 registered the ones in model_limits
-- (none yet, on a fresh database).
insert into models (id, description) values
    ('gpt-4o',      'GPT-4o'),
    ('gpt-4o-mini', 'GPT-4o mini'),
    ('gpt-4.1',     'GPT-4.1');

-- alice and bob of chat-app share the team-a bucket. Other chat-app users get a
-- personal bucket on first use (AUTO_CREATE_BUCKETS=true).
insert into buckets (id, client_app_id, name) values
    ('00000000-0000-0000-0000-00000000a001', 'chat-app', 'team-a');
insert into bucket_members (client_app_id, subject, bucket_id) values
    ('chat-app', 'alice', '00000000-0000-0000-0000-00000000a001'),
    ('chat-app', 'bob',   '00000000-0000-0000-0000-00000000a001');

-- Per bucket (scope 'bucket', the default).
insert into model_limits (client_app_id, model, kind, amount) values
    -- chat-app on gpt-4o: 5 requests AND 1000 tokens per month, per bucket
    ('chat-app',  'gpt-4o',      'requests', 5),
    ('chat-app',  'gpt-4o',      'tokens',   1000),
    -- chat-app on any other registered model: one shared budget
    ('chat-app',  '*',           'requests', 10000),
    ('chat-app',  '*',           'tokens',   1000000),
    -- batch-app may only use gpt-4o-mini, with a token budget only
    ('batch-app', 'gpt-4o-mini', 'tokens',   5000000),
    -- API keys made in the portal: every registered model, one shared budget
    ('gateway-portal', '*',      'tokens',   100000);
