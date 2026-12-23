-- Example configuration used by the local test setup. All limits are per calendar month.

-- chat-app lets its users (with the Gateway.User role) manage their own API keys;
-- batch-app doesn't.
insert into client_applications (id, name, self_service) values
    ('chat-app',  'Chat application', true),
    ('batch-app', 'Batch summariser', false);

-- The portal (portal/). Its users manage their own API keys there, for any
-- client application with self-service: gateway-portal itself or chat-app.
insert into client_applications (id, name, self_service) values
    ('gateway-portal', 'Gateway portal', true);

-- Models that can be called.
insert into models (id, description) values
    ('gpt-4o',      'GPT-4o'),
    ('gpt-4o-mini', 'GPT-4o mini'),
    ('gpt-4.1',     'GPT-4.1');

-- Token budgets per bucket, per month.
insert into model_limits (client_app_id, model, bucket_tokens) values
    -- chat-app on gpt-4o: 1000 tokens per bucket
    ('chat-app',       'gpt-4o',      1000),
    -- chat-app on any other registered model (null model): one shared budget
    ('chat-app',       null,          1000000),
    -- batch-app may only use gpt-4o-mini
    ('batch-app',      'gpt-4o-mini', 5000000),
    -- API keys made in the portal: every registered model, one shared budget
    ('gateway-portal', null,          100000);
