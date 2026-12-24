-- Example configuration used by the local test setup. All limits are per calendar month.

-- Members of the group chat-app-key-users (in the token's groups claim) may manage
-- their own API keys in chat-app; batch-app has no self-service. On Entra ID, a
-- group is named by its object ID.
insert into client_applications (id, name, self_service_group) values
    ('chat-app',  'Chat application', 'chat-app-key-users'),
    ('batch-app', 'Batch summariser', null);

-- The portal (portal/). Its users manage their own API keys there, for each client
-- application whose group they are in: gateway-portal itself (portal-key-users) or
-- chat-app (chat-app-key-users).
insert into client_applications (id, name, self_service_group) values
    ('gateway-portal', 'Gateway portal', 'portal-key-users');

-- Models that can be called.
insert into models (id, description) values
    ('gpt-4o',      'GPT-4o'),
    ('gpt-4o-mini', 'GPT-4o mini'),
    ('gpt-4.1',     'GPT-4.1');

-- Token budgets per user bucket, per month.
insert into model_limits (client_app_id, model, user_tokens) values
    -- chat-app on gpt-4o: 1000 tokens per bucket
    ('chat-app',       'gpt-4o',      1000),
    -- chat-app on any other registered model (null model): one shared budget
    ('chat-app',       null,          1000000),
    -- batch-app may only use gpt-4o-mini
    ('batch-app',      'gpt-4o-mini', 5000000),
    -- API keys made in the portal: every registered model, one shared budget
    ('gateway-portal', null,          100000);
