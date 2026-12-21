-- Example configuration used by the local test setup. All limits are per calendar month.

insert into client_applications (id, name) values
    ('chat-app',  'Chat application'),
    ('batch-app', 'Batch summariser');

-- alice and bob of chat-app share the team-a bucket. Other chat-app users get a
-- personal bucket on first use (AUTO_CREATE_BUCKETS=true).
insert into buckets (id, client_app_id, name) values
    ('00000000-0000-0000-0000-00000000a001', 'chat-app', 'team-a');
insert into bucket_members (client_app_id, subject, bucket_id) values
    ('chat-app', 'alice', '00000000-0000-0000-0000-00000000a001'),
    ('chat-app', 'bob',   '00000000-0000-0000-0000-00000000a001');

insert into model_limits (client_app_id, model, kind, amount) values
    -- chat-app on gpt-4o: 5 requests AND 1000 tokens per month, per bucket
    ('chat-app',  'gpt-4o',      'requests', 5),
    ('chat-app',  'gpt-4o',      'tokens',   1000),
    -- chat-app on any other model: one shared budget
    ('chat-app',  '*',           'requests', 10000),
    ('chat-app',  '*',           'tokens',   1000000),
    -- batch-app may only use gpt-4o-mini, with a token budget only
    ('batch-app', 'gpt-4o-mini', 'tokens',   5000000);
