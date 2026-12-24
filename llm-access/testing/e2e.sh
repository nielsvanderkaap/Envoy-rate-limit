#!/usr/bin/env bash
# End-to-end test against the docker compose stack (docker compose -p llmgw up -d --build).
set -u
GW=http://localhost:10000
IDP=http://localhost:9000
pass=0 fail=0

token() { # client_id sub [extra query]
  curl -s "$IDP/token?client_id=$1&sub=$2${3:-}" | sed -E 's/.*"access_token":"([^"]+)".*/\1/'
}

# chat <expected status> <description> <model> <tokens> <curl auth args...>
chat() {
  local want=$1 desc=$2 model=$3 tokens=$4; shift 4
  local out code
  out=$(curl -s -o /dev/null -D - -X POST "$GW/v1/chat/completions" \
        -H 'content-type: application/json' -H "x-fake-tokens: $tokens" \
        -d "{\"model\":\"$model\",\"stream\":true}" "$@")
  code=$(printf '%s' "$out" | head -1 | awk '{print $2}')
  check "$want" "$code" "$desc"
  LAST_HEADERS=$out
  sleep 0.4   # the token charge is sent when the stream completes
}

check() { # want got desc
  if [ "$1" = "$2" ]; then pass=$((pass+1)); echo "  ok   $3 ($2)"
  else fail=$((fail+1)); echo "  FAIL $3: want $1, got $2"; fi
}

hdr() { printf '%s' "$LAST_HEADERS" | tr -d '\r' | grep -i "^$1:" | head -1 | cut -d' ' -f2-; }

# req <method> <path> <token or ""> [json body]: sets CODE and BODY.
req() {
  local args=(-s -w '\n%{http_code}' -X "$1" "$GW$2")
  [ -n "$3" ] && args+=(-H "authorization: Bearer $3")
  [ -n "${4:-}" ] && args+=(-H 'content-type: application/json' -d "$4")
  local out; out=$(curl "${args[@]}")
  CODE=$(printf '%s' "$out" | tail -1)
  BODY=$(printf '%s' "$out" | sed '$d')
}
has() { # want(yes|no) needle desc: does BODY contain needle?
  case "$BODY" in *"$2"*) check "$1" yes "$3";; *) check "$1" no "$3";; esac
}
# The bucket id llm-access derives (store.BucketID): the first 128 bits of a SHA-256.
bucket_id() { # client [subject]
  if [ -n "${2:-}" ]; then printf 'user:%d:%s:%s' "${#1}" "$1" "$2"; else printf 'client:%d:%s' "${#1}" "$1"; fi |
    sha256sum | cut -c1-32
}
ALICE_BUCKET=$(bucket_id chat-app alice)
field() { printf '%s' "$BODY" | sed -E "s/.*\"$1\":\"([^\"]+)\".*/\1/"; }

# Self-service API keys go by group (seed.sql): chat-app-key-users for chat-app,
# portal-key-users for gateway-portal. alice is in both, bob only in chat-app's.
ALICE=$(token chat-app alice '&groups=chat-app-key-users,portal-key-users')
BOB=$(token chat-app bob '&groups=chat-app-key-users')
CAROL=$(token chat-app carol)
BATCH=$(token batch-app svc-1)
# The admin's token is for an unregistered client (an admin tool): that's allowed.
ADMIN=$(token admin-portal root '&roles=Gateway.Admin')

echo "== Authentication"
chat 401 "no credentials"                 gpt-4o 1
chat 401 "bearer that is not a JWT"       gpt-4o 1 -H "authorization: Bearer nonsense"
chat 403 "JWT with the wrong audience"    gpt-4o 1 -H "authorization: Bearer $(token chat-app alice '&aud=other')"
chat 401 "expired JWT"                    gpt-4o 1 -H "authorization: Bearer $(token chat-app alice '&ttl=-120')"
chat 403 "JWT of an unregistered client"  gpt-4o 1 -H "authorization: Bearer $(token unknown-app alice)"
chat 401 "unknown API key"                gpt-4o 1 -H "authorization: Bearer GW_doesnotexist"

echo "== Model checks"
chat 403 "batch-app may not use gpt-4o"   gpt-4o 1 -H "authorization: Bearer $BATCH"
chat 200 "batch-app on gpt-4o-mini"       gpt-4o-mini 1 -H "authorization: Bearer $BATCH"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW/v1/chat/completions" -H 'content-type: application/json' -H "authorization: Bearer $ALICE" -d '{"stream":true}')
check 400 "$code" "request without a model"

echo "== OAuth2 call; credentials stripped before the backend"
chat 200 "alice via OAuth2, 300 tokens"   gpt-4o 300 -H "authorization: Bearer $ALICE"
check false "$(hdr x-backend-saw-authorization)" "backend received no Authorization header"
check false "$(hdr x-backend-saw-jwt-payload)" "backend received no token payload"
check "$ALICE_BUCKET" "$(hdr x-backend-saw-bucket)" "alice's bucket is derived from (chat-app, alice)"

echo "== API keys (users manage their own in the admin API)"
KEYS=/v1/admin/clients/chat-app/api-keys
resp=$(curl -s -w '\n%{http_code}' -X POST "$GW$KEYS" -H "authorization: Bearer $ALICE" -H 'content-type: application/json' -d '{"name":"laptop","expires_in_days":30}')
check 201 "$(printf '%s' "$resp" | tail -1)" "alice creates an API key"
KEY=$(printf '%s' "$resp" | head -1 | sed -E 's/.*"key":"([^"]+)".*/\1/')
KEY_ID=$(printf '%s' "$resp" | head -1 | sed -E 's/.*"id":"([^"]+)".*/\1/')
case "$KEY" in GW_*) check yes yes "key starts with GW_";; *) check yes "no ($KEY)" "key starts with GW_";; esac
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW$KEYS" -H "authorization: Bearer $KEY" -d '{"name":"x"}')
check 401 "$code" "an API key cannot create API keys"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW$KEYS" -H "x-gw-subject: alice" -H "x-gw-roles: admin" -H "x-gw-client-app: chat-app" -H "x-gw-bucket: $ALICE_BUCKET" -H "x-gw-auth-method: oauth2")
check 401 "$code" "forged x-gw-* headers without a token"
# The admin API and /v1/me trust the token payload jwt_authn forwards in x-jwt-payload.
FORGED=$(printf '{"sub":"root","client_id":"chat-app","roles":["Gateway.Admin"]}' | base64 | tr -d '\n=' | tr '+/' '-_')
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/v1/admin/models" -H "x-jwt-payload: $FORGED")
check 401 "$code" "forged x-jwt-payload without a token"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/v1/admin/models" -H "authorization: Bearer $BOB" -H "x-jwt-payload: $FORGED")
check 403 "$code" "forged admin x-jwt-payload with a user's token"
BODY=$(curl -s "$GW/v1/me" -H "authorization: Bearer $BOB" -H "x-jwt-payload: $FORGED")
has yes '"subject":"bob"' ".../v1/me sees the token's sub, not the forged one"

echo "== One budget per user: 1000 tokens/month on gpt-4o, for OAuth2 and API keys together"
chat 200 "API key as Bearer, 300 tokens"  gpt-4o 300 -H "authorization: Bearer $KEY"
check "$ALICE_BUCKET" "$(hdr x-backend-saw-bucket)" "alice's key counts against her bucket"
check false "$(hdr x-backend-saw-authorization)" "backend received no API key"
chat 401 "API key in x-api-key is refused"  gpt-4o 300 -H "x-api-key: $KEY"
chat 401 "API key with lowercase gw_ prefix" gpt-4o 300 -H "authorization: Bearer gw_${KEY#GW_}"
chat 200 "API key, lowercase bearer, 300"  gpt-4o 300 -H "authorization: bearer $KEY"
chat 200 "alice via OAuth2 again, 300"     gpt-4o 300 -H "authorization: Bearer $ALICE"
chat 429 "bucket over its token budget"   gpt-4o 300 -H "authorization: Bearer $ALICE"
chat 429 "...also for the API key"        gpt-4o 1   -H "authorization: Bearer $KEY"
chat 200 "bob has his own bucket and budget" gpt-4o 300 -H "authorization: Bearer $BOB"
bob_bucket=$(hdr x-backend-saw-bucket)
check yes "$([ -n "$bob_bucket" ] && [ "$bob_bucket" != "$ALICE_BUCKET" ] && echo yes || echo "no ($bob_bucket)")" "bob is not in alice's bucket"
chat 200 "other model uses the '*' limits" gpt-4.1 10 -H "authorization: Bearer $ALICE"

echo "== Token budgets only: carol has her own bucket, 1000 tokens/month on gpt-4o"
for i in 1 2 3 4 5 6 7 8; do chat 200 "carol call $i" gpt-4o 1 -H "authorization: Bearer $CAROL"; done
chat 200 "carol, 1000 tokens"             gpt-4o 1000 -H "authorization: Bearer $CAROL"
chat 429 "carol over her token budget"    gpt-4o 1 -H "authorization: Bearer $CAROL"
# The window is the calendar month: the reset is the 1st of next month, 00:00 UTC.
reset=$(hdr x-ratelimit-reset)
want=$(( $(date -u -d "$(date -u +%Y-%m-01) +1 month" +%s) - $(date -u +%s) ))
diff=$(( ${reset:-0} - want )); diff=${diff#-}
check yes "$([ "$diff" -le 5 ] && echo yes || echo "no (reset=$reset, expected ~$want)")" "limit resets at the start of next month"

echo "== List and revoke"
list=$(curl -s "$GW$KEYS" -H "authorization: Bearer $ALICE")
case "$list" in *"$KEY_ID"*) check yes yes "alice lists her key";; *) check yes no "alice lists her key";; esac
case "$list" in *"$KEY"*) check no yes "list does not reveal the key";; *) check no no "list does not reveal the key";; esac
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW$KEYS/$KEY_ID" -H "authorization: Bearer $BOB")
check 404 "$code" "bob cannot revoke alice's key"
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW$KEYS/$KEY_ID" -H "authorization: Bearer $ALICE")
check 204 "$code" "alice revokes her key"
sleep 2.5   # CACHE_TTL in the test stack
chat 401 "revoked key is rejected"        gpt-4.1 1 -H "authorization: Bearer $KEY"

echo "== Users: only their own keys, in client applications whose group they are in"
req POST $KEYS "$CAROL" '{"name":"x"}'
check 403 "$CODE" "carol is in no group"
req POST $KEYS "$(token chat-app carol '&roles=Gateway.User')" '{"name":"x"}'
check 403 "$CODE" "the old Gateway.User role grants nothing"
req POST $KEYS "$(token chat-app carol '&groups=portal-key-users')" '{"name":"x"}'
check 403 "$CODE" "another client application's group doesn't count"
req POST $KEYS "$(token chat-app carol '&groups=CHAT-APP-KEY-USERS')" '{"name":"x"}'
check 403 "$CODE" "groups are compared exactly"
req POST $KEYS "$(token chat-app alice '&groups_overage=1')" '{"name":"x"}'
check 403 "$CODE" "a token with too many groups to list (overage)"
has yes 'too many groups' "...says so"
req POST /v1/admin/clients/batch-app/api-keys "$(token batch-app svc-1 '&groups=chat-app-key-users')" '{"name":"x"}'
check 403 "$CODE" "batch-app has no self-service group"
req GET /v1/admin/clients/batch-app/api-keys "$ALICE"
check 403 "$CODE" "alice can't use batch-app's keys (no self-service group)"
req GET /v1/admin/clients/nope/api-keys "$ALICE"
check 403 "$CODE" "...nor an unregistered client application's"
req GET /v1/admin/clients/chat-app "$ALICE"
check 403 "$CODE" "...nor the client application itself"
req GET /v1/admin/models "$ALICE"
check 403 "$CODE" "...nor the rest of the admin API"
req GET "$KEYS?subject=bob" "$ALICE"
check 403 "$CODE" "alice can't list bob's keys"
req GET "$KEYS?type=client" "$ALICE"
check 403 "$CODE" "...nor the client application's"
req POST $KEYS "$ALICE" '{"name":"x","subject":"bob"}'
check 403 "$CODE" "alice can't create a key for bob"
req POST $KEYS "$ALICE" '{"name":"x","subject":"alice","extra":1}'
check 400 "$CODE" "unknown fields are refused"
req GET "$KEYS?subject=alice" "$ALICE"
check 200 "$CODE" "alice may name herself as the subject"

echo "== Users: a key for another client application, picked in the portal"
# Signed in to the portal, alice creates a key for chat-app: sub is the same user
# in every client application, so it counts against her own bucket in chat-app.
ALICE_PORTAL=$(token gateway-portal alice '&groups=chat-app-key-users,portal-key-users')
req POST $KEYS "$ALICE_PORTAL" '{"name":"from the portal","expires_in_days":7}'
check 201 "$CODE" "alice creates a chat-app key with her portal token"
has yes '"client_app_id":"chat-app","subject":"alice","created_by":"alice"' "...for herself, in chat-app"
PORTAL_KEY=$(field key)
PORTAL_KEY_ID=$(field id)
chat 200 "the key calls a model as chat-app"  gpt-4.1 5 -H "authorization: Bearer $PORTAL_KEY"
check "$ALICE_BUCKET" "$(hdr x-backend-saw-bucket)" "...counted against alice's chat-app bucket"
req GET $KEYS "$ALICE"
has yes "$PORTAL_KEY_ID" "alice sees it when signed in to chat-app too"
BOB_PORTAL=$(token gateway-portal bob '&groups=chat-app-key-users')
req GET $KEYS "$BOB_PORTAL"
has no "$PORTAL_KEY_ID" "bob doesn't see it"
req GET /v1/admin/clients/gateway-portal/api-keys "$BOB_PORTAL"
check 403 "$CODE" "bob isn't in gateway-portal's group"
req GET /v1/admin/clients/gateway-portal/api-keys "$ALICE_PORTAL"
check 200 "$CODE" "alice is"
req POST /v1/admin/clients/batch-app/api-keys "$ALICE_PORTAL" '{"name":"x"}'
check 403 "$CODE" "not in batch-app (no self-service group)"
req DELETE "$KEYS/$PORTAL_KEY_ID" "$ALICE_PORTAL"
check 204 "$CODE" "alice revokes it from the portal"

echo "== Admin API: access"
req GET /v1/admin/models ""
check 401 "$CODE" "no token"
req GET /v1/admin/models "GW_doesnotexist"
check 401 "$CODE" "an API key"
req GET /v1/admin/models "$ALICE"
check 403 "$CODE" "a self-service group is not enough"
req GET /v1/admin/models "$ADMIN"
check 200 "$CODE" "admin lists models"
has yes '"id":"gpt-4o"' "gpt-4o is registered"

echo "== Admin API: models"
req PUT /v1/admin/models/gpt-global "$ADMIN" '{"description":"global limit test","monthly_token_limit":500}'
check 201 "$CODE" "create gpt-global, 500 tokens/month for everyone"
req PUT /v1/admin/models/gpt-global "$ADMIN" '{"description":"global limit test","monthly_token_limit":500}'
check 200 "$CODE" "put again updates it"
req PUT /v1/admin/models/gpt-client "$ADMIN" '{}'
check 201 "$CODE" "create gpt-client, no global limit"
req PUT /v1/admin/models/gpt-x "$ADMIN" '{"monthly_token_limit":-1}'
check 400 "$CODE" "negative limit"
req PUT /v1/admin/models/gpt-x "$ADMIN" '{"tokens":1}'
check 400 "$CODE" "unknown field"
req PUT /v1/admin/models/prov/model-a "$ADMIN" '{}'
check 201 "$CODE" "model id with a provider prefix"
req GET /v1/admin/models/prov/model-a "$ADMIN"
check 200 "$CODE" "get it"
req DELETE /v1/admin/models/prov/model-a "$ADMIN"
check 204 "$CODE" "delete it"
req GET /v1/admin/models/prov/model-a "$ADMIN"
check 404 "$CODE" "it is gone"

echo "== Admin API: client limits"
req PUT /v1/admin/clients/chat-app/limits/gpt-client "$ADMIN" '{"bucket_tokens":100000,"client_tokens":500}'
check 200 "$CODE" "chat-app on gpt-client: 500 tokens/month for the whole client"
req PUT /v1/admin/clients/batch-app/limits/gpt-client "$ADMIN" '{"bucket_tokens":100000}'
check 200 "$CODE" "batch-app on gpt-client"
req PUT /v1/admin/clients/batch-app/limits/gpt-global "$ADMIN" '{"bucket_tokens":100000}'
check 200 "$CODE" "batch-app on gpt-global"
req PUT /v1/admin/clients/batch-app/limits/gpt-nope "$ADMIN" '{"bucket_tokens":1}'
check 400 "$CODE" "limits for an unregistered model"
req PUT /v1/admin/clients/batch-app/limits/gpt-client "$ADMIN" '{"bucket_tokens":1,"other":1}'
check 400 "$CODE" "an unknown field is refused"
req PUT /v1/admin/clients/batch-app/limits/gpt-client "$ADMIN" '{"client_tokens":4294967296}'
check 400 "$CODE" "budget over uint32"
req PUT /v1/admin/clients/batch-app/limits/gpt-client "$ADMIN" '{}'
check 400 "$CODE" "no limits at all"
req PUT /v1/admin/clients/nope/limits/gpt-client "$ADMIN" '{"bucket_tokens":1}'
check 404 "$CODE" "unknown client"
req GET /v1/admin/clients/chat-app "$ADMIN"
check 200 "$CODE" "get chat-app"
has yes '{"model":"gpt-client","bucket_tokens":100000,"client_tokens":500}' "chat-app shows its gpt-client limits"
has yes '{"model":"*","bucket_tokens":1000000}' "chat-app shows its '*' limits (a null model)"
req PUT '/v1/admin/clients/batch-app/limits/*' "$ADMIN" '{"bucket_tokens":7}'
check 200 "$CODE" "batch-app gets '*' limits"
req PUT '/v1/admin/clients/batch-app/limits/*' "$ADMIN" '{"bucket_tokens":8,"client_tokens":9}'
check 200 "$CODE" "...replaced"
req GET /v1/admin/clients/batch-app "$ADMIN"
has yes '{"model":"*","bucket_tokens":8,"client_tokens":9}' "batch-app shows the replaced '*' limits once"
has no '"bucket_tokens":7' "...not the old ones"
req DELETE '/v1/admin/clients/batch-app/limits/*' "$ADMIN"
check 204 "$CODE" "take the '*' limits away from batch-app"
req DELETE '/v1/admin/clients/batch-app/limits/*' "$ADMIN"
check 404 "$CODE" "...only once"
req PUT /v1/admin/models/gpt-tmp "$ADMIN" '{}'
req PUT /v1/admin/clients/batch-app/limits/gpt-tmp "$ADMIN" '{"bucket_tokens":1}'
check 200 "$CODE" "batch-app on gpt-tmp"
req DELETE /v1/admin/models/gpt-tmp "$ADMIN"
check 204 "$CODE" "delete model gpt-tmp"
req GET /v1/admin/clients/batch-app "$ADMIN"
has no '"model":"gpt-tmp"' "...its limits are gone with it"

echo "== Global token limit: gpt-global has 500 tokens/month for all clients"
chat 200 "chat-app (dave) 300 tokens"      gpt-global 300 -H "authorization: Bearer $(token chat-app dave)"
chat 200 "batch-app 300 tokens"            gpt-global 300 -H "authorization: Bearer $BATCH"
chat 429 "chat-app (carol) over the limit" gpt-global 1   -H "authorization: Bearer $CAROL"
chat 429 "...and batch-app"                gpt-global 1   -H "authorization: Bearer $BATCH"

echo "== Client token limit: chat-app has 500 tokens/month on gpt-client, all buckets together"
chat 200 "erin 300 tokens"                 gpt-client 300 -H "authorization: Bearer $(token chat-app erin)"
chat 200 "frank 300 tokens"                gpt-client 300 -H "authorization: Bearer $(token chat-app frank)"
chat 429 "gina, a new bucket, over it"     gpt-client 1   -H "authorization: Bearer $(token chat-app gina)"
chat 200 "batch-app is not affected"       gpt-client 300 -H "authorization: Bearer $BATCH"

echo "== Models the admin hasn't registered or has disabled"
chat 403 "unregistered model, even with '*' limits" gpt-unregistered 1 -H "authorization: Bearer $ALICE"
req PUT /v1/admin/models/gpt-client "$ADMIN" '{"enabled":false}'
check 200 "$CODE" "disable gpt-client"
sleep 2.5   # CACHE_TTL in the test stack
chat 403 "disabled model"                  gpt-client 1 -H "authorization: Bearer $BATCH"
req DELETE /v1/admin/clients/batch-app/limits/gpt-global "$ADMIN"
check 204 "$CODE" "take gpt-global away from batch-app"
req DELETE /v1/admin/clients/batch-app/limits/gpt-global "$ADMIN"
check 404 "$CODE" "...only once"

echo "== Admin API: API keys for users and clients"
req POST /v1/admin/clients/chat-app/api-keys "$ADMIN" '{"name":"for hank","subject":"hank","expires_in_days":1}'
check 201 "$CODE" "admin creates a key for user hank"
HANK_KEY=$(field key); HANK_KEY_ID=$(field id)
has yes '"created_by":"root"' "...recorded as created by the admin"
chat 200 "hank's key"                      gpt-4.1 1 -H "authorization: Bearer $HANK_KEY"
key_bucket=$(hdr x-backend-saw-bucket)
chat 200 "hank via OAuth2"                 gpt-4.1 1 -H "authorization: Bearer $(token chat-app hank)"
check "$key_bucket" "$(hdr x-backend-saw-bucket)" "the key counts against hank's own bucket"
req GET $KEYS "$(token chat-app hank '&groups=chat-app-key-users')"
has yes "$HANK_KEY_ID" "hank lists the key the admin made for him"
req GET $KEYS "$ALICE"
has no "$HANK_KEY_ID" "alice doesn't see hank's key"
req POST /v1/admin/clients/chat-app/api-keys "$ADMIN" '{"name":"chat-app backend"}'
check 201 "$CODE" "admin creates a key for the client application"
CLIENT_KEY=$(field key); CLIENT_KEY_ID=$(field id)
chat 200 "the client's key"                gpt-4.1 1 -H "authorization: Bearer $CLIENT_KEY"
check false "$([ "$(hdr x-backend-saw-bucket)" = "$key_bucket" ] && echo true || echo false)" "...counts against another bucket"
check "$(bucket_id chat-app)" "$(hdr x-backend-saw-bucket)" "...the client application's own"
req GET "/v1/admin/clients/chat-app/api-keys?type=client" "$ADMIN"
has yes "$CLIENT_KEY_ID" "list the client's own keys"
req DELETE "$KEYS/$CLIENT_KEY_ID" "$ALICE"
check 404 "$CODE" "alice can't revoke the client's key"
has no "$HANK_KEY_ID" "...without the users' keys"
req GET "/v1/admin/clients/chat-app/api-keys?subject=hank" "$ADMIN"
has yes "$HANK_KEY_ID" "list hank's keys"
has no "$CLIENT_KEY_ID" "...without the client's"
req DELETE "/v1/admin/clients/batch-app/api-keys/$CLIENT_KEY_ID" "$ADMIN"
check 404 "$CODE" "revoke through the wrong client"
req DELETE "/v1/admin/clients/chat-app/api-keys/$CLIENT_KEY_ID" "$ADMIN"
check 204 "$CODE" "admin revokes the client's key"
req POST /v1/admin/clients/nope/api-keys "$ADMIN" '{"name":"x"}'
check 404 "$CODE" "key for an unknown client"
sleep 2.5   # CACHE_TTL in the test stack
chat 401 "revoked client key is rejected"  gpt-4.1 1 -H "authorization: Bearer $CLIENT_KEY"

echo "== Admin API: clients and their self-service group"
req PUT /v1/admin/clients/temp-app "$ADMIN" '{"name":"Temporary"}'
check 201 "$CODE" "create a client application"
has yes '"self_service_group":null' "no self-service group by default"
req PUT /v1/admin/clients/temp-app "$ADMIN" '{"name":"Temporary","self_service":true}'
check 400 "$CODE" "the old self_service field is refused"
req PUT /v1/admin/clients/temp-app "$ADMIN" '{"name":"Temporary","self_service_group":"two words"}'
check 400 "$CODE" "a group with a space is refused"
req PUT /v1/admin/clients/temp-app "$ADMIN" '{"name":"Temporary","self_service_group":"  "}'
check 200 "$CODE" "an empty group..."
has yes '"self_service_group":null' "...is no self-service group"
req PUT /v1/admin/clients/chat-app "$ADMIN" '{"name":"Chat application","self_service_group":"other-group"}'
check 200 "$CODE" "give chat-app another group"
has yes '"self_service_group":"other-group"' "...stored"
req POST $KEYS "$ALICE" '{"name":"x"}'
check 403 "$CODE" "alice can no longer create keys"
req POST $KEYS "$(token chat-app ivan '&groups=x,other-group')" '{"name":"x"}'
check 201 "$CODE" "a member of the new group can, at once"
req PUT /v1/admin/clients/chat-app "$ADMIN" '{"name":"Chat application"}'
check 200 "$CODE" "clear chat-app's group"
req GET $KEYS "$(token chat-app ivan '&groups=other-group')"
check 403 "$CODE" "...nobody has self-service"
req PUT /v1/admin/clients/chat-app "$ADMIN" '{"name":"Chat application","self_service_group":"chat-app-key-users"}'
check 200 "$CODE" "set it back"
req DELETE /v1/admin/clients/temp-app "$ADMIN"
check 204 "$CODE" "delete the client application"
req GET /v1/admin/clients/temp-app "$ADMIN"
check 404 "$CODE" "it is gone"

echo "== /v1/me: who the caller is, for the portal"
req GET /v1/me ""
check 401 "$CODE" "/v1/me without a token"
req GET /v1/me "GW_doesnotexist"
check 401 "$CODE" "/v1/me with an API key"
req GET /v1/me "$CAROL"
check 200 "$CODE" "/v1/me without roles or groups"
has yes '"roles":[]' "...no roles"
has yes '"self_service_clients":[]' "...and no client applications to pick"
req GET /v1/me "$ALICE"
has yes '"subject":"alice","client_app":"chat-app","roles":[],"self_service":true' "alice: no role, self-service in chat-app"
has yes '"self_service_clients":[{"id":"chat-app","name":"Chat application"},{"id":"gateway-portal","name":"Gateway portal"}]' "...the client applications she may pick, not batch-app"
req GET /v1/me "$ADMIN"
has yes '"roles":["admin"],"self_service":false' "admin: admin role, unregistered client"
has yes '"groups_overage":false' "...her groups are listed"
req GET /v1/me "$BOB"
has yes '"self_service_clients":[{"id":"chat-app","name":"Chat application"}]' "bob: only chat-app"
req GET /v1/me "$(token batch-app svc-1 '&groups=chat-app-key-users')"
has yes '"self_service":false,"self_service_clients":[{"id":"chat-app","name":"Chat application"}]' "batch-app has no self-service; chat-app's group still counts"
req GET /v1/me "$(token chat-app alice '&groups_overage=1')"
has yes '"self_service":false,"self_service_clients":[],"groups_overage":true' "overage: no client applications, and says why"

echo "== Portal (nginx): security headers, configuration and the API proxy"
PORTAL=http://localhost:3000
phdr() { curl -s -o /dev/null -D - "$PORTAL$1" | tr -d '\r' | grep -i "^$2:" | head -1 | cut -d' ' -f2-; }
csp=$(phdr / content-security-policy)
case "$csp" in *"script-src 'self';"*"frame-ancestors 'none'"*"require-trusted-types-for 'script'"*) check yes yes "strict CSP on the app";; *) check yes no "strict CSP on the app: $csp";; esac
check "nosniff" "$(phdr / x-content-type-options)" "X-Content-Type-Options"
check "no-referrer" "$(phdr /keys referrer-policy)" "Referrer-Policy on an app route"
check "same-origin" "$(phdr / cross-origin-opener-policy)" "Cross-Origin-Opener-Policy"
check "no-store" "$(phdr /v1/me cache-control)" "no-store on the API (also on a 401)"
check "nosniff" "$(phdr /v1/me x-content-type-options)" "security headers on proxied API responses"
check 200 "$(curl -s -o /dev/null -w '%{http_code}' $PORTAL/admin/clients/chat-app)" "an app route serves index.html"
check 404 "$(curl -s -o /dev/null -w '%{http_code}' $PORTAL/assets/missing.js)" "a missing asset is a 404"
check 403 "$(curl -s -o /dev/null -w '%{http_code}' -X POST $PORTAL/)" "only GET on the app"
BODY=$(curl -s $PORTAL/config.json)
has yes '"client_id":"gateway-portal"' "/config.json"
CODE=$(curl -s -o /dev/null -w '%{http_code}' $PORTAL/v1/me -H "authorization: Bearer $ALICE")
check 200 "$CODE" "/v1/me through the portal"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST $PORTAL/v1/chat/completions -H "authorization: Bearer $ALICE" -d '{"model":"gpt-4.1"}')
check 404 "$CODE" "the LLM API isn't proxied by the portal"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -H 'cookie: session=x' $PORTAL$KEYS -H "authorization: Bearer $ALICE")
check 200 "$CODE" "own keys through the portal"
CODE=$(curl -s -o /dev/null -w '%{http_code}' $PORTAL/v1/api-keys -H "authorization: Bearer $ALICE")
check 404 "$CODE" "the old /v1/api-keys is gone"

echo "== Portal sign-in at the fake IdP: authorization code + PKCE"
V=$(head -c 32 /dev/urandom | openssl base64 -A | tr '+/' '-_' | tr -d '=')
C=$(printf '%s' "$V" | openssl dgst -sha256 -binary | openssl base64 -A | tr '+/' '-_' | tr -d '=')
AUTHZ="response_type=code&client_id=gateway-portal&redirect_uri=$PORTAL/callback&scope=openid%20profile%20Gateway.Access&state=s1&code_challenge=$C&code_challenge_method=S256"
CODE=$(curl -s -o /dev/null -w '%{http_code}' "$IDP/authorize?${AUTHZ/$PORTAL\/callback/https://evil.example/cb}")
check 400 "$CODE" "an unregistered redirect_uri is refused"
LOC=$(curl -s -o /dev/null -w '%{redirect_url}' -X POST "$IDP/authorize" -d "$AUTHZ&sub=pat&groups=portal-key-users&signin=1")
case "$LOC" in "$PORTAL/callback?code="*"&state=s1"|"$PORTAL/callback?state=s1&code="*) check yes yes "sign-in redirects with a code";; *) check yes no "sign-in redirects with a code: $LOC";; esac
AUTH_CODE=$(printf '%s' "$LOC" | sed -E 's/.*[?&]code=([^&]+).*/\1/')
tok() { curl -s -X POST "$IDP/token" -d "grant_type=authorization_code&client_id=gateway-portal&redirect_uri=$PORTAL/callback&code=$AUTH_CODE&code_verifier=$1"; }
BODY=$(tok wrong-verifier)
has yes invalid_grant "a wrong code_verifier is refused"
LOC=$(curl -s -o /dev/null -w '%{redirect_url}' -X POST "$IDP/authorize" -d "$AUTHZ&sub=pat&groups=portal-key-users&signin=1")
AUTH_CODE=$(printf '%s' "$LOC" | sed -E 's/.*[?&]code=([^&]+).*/\1/')
BODY=$(tok "$V")
has yes '"id_token"' "the code and verifier give an ID token"
has no '"refresh_token"' "...and no refresh token (the portal doesn't request offline_access)"
PAT=$(field access_token)
BODY=$(tok "$V")
has yes invalid_grant "a code works once"
BODY=$(curl -s $PORTAL/v1/me -H "authorization: Bearer $PAT")
has yes '"subject":"pat","client_app":"gateway-portal","roles":[],"self_service":true' "the portal's token, with the groups from the form, is accepted by the gateway"
BODY=$(curl -s -X POST "$IDP/token" -d "grant_type=refresh_token&client_id=gateway-portal&refresh_token=x")
has yes unsupported_grant_type "no refresh token grant"

echo "== Access logs"
# The admin API and /v1/me have no ext_authz: the log takes the sub from the token.
MARK="e2e-$(date +%s)-$RANDOM"
req GET "/v1/me?mark=$MARK" "$ALICE"
req GET "/v1/admin/models?mark=$MARK" "$ADMIN"
req GET "/v1/admin/models?mark=$MARK-denied" "$BOB"
sleep 1   # the last request's record is written when its stream completes
logged_sub() { # path: the sub in Envoy's stdout access log line of that request
  local line i
  for i in $(seq 30); do   # Envoy flushes the stdout log every 10 seconds
    line=$(docker compose -p llmgw logs --no-log-prefix envoy 2>/dev/null | grep -F " $1 " | head -1)
    [ -n "$line" ] && break
    sleep 1
  done
  printf '%s' "$line" | grep -o ' sub=[^ ]*' | cut -d= -f2
}
check alice "$(logged_sub "/v1/me?mark=$MARK")" "/v1/me is logged with the caller's sub"
check root "$(logged_sub "/v1/admin/models?mark=$MARK")" "the admin API is logged with the caller's sub"
check bob "$(logged_sub "/v1/admin/models?mark=$MARK-denied")" "...also when refused (403)"
# The same sub in the OTLP record (the collector prints each record with its attributes).
otlp_sub() { # path
  docker compose -p llmgw logs --no-log-prefix otel-collector 2>/dev/null |
    awk -v p="$1" '/LogRecord #/ { if (hit) exit; sub_="" } /user\.sub: Str\(/ { sub_=$0 } index($0, "url.path: Str(" p ")") { hit=1 } END { if (hit) print sub_ }' |
    sed -E 's/.*user\.sub: Str\(([^)]*)\).*/\1/'
}
check alice "$(otlp_sub "/v1/me?mark=$MARK")" "OTLP: /v1/me has user.sub"
check root "$(otlp_sub "/v1/admin/models?mark=$MARK")" "OTLP: the admin API has user.sub"
stats=$(curl -s localhost:9901/stats)
stat() { printf '%s\n' "$stats" | grep "^$1: " | cut -d' ' -f2; }
check "$(stat http.llm.downstream_rq_completed)" "$(stat access_logs.open_telemetry_access_log.logs_written)" "every request produced an OTLP log record"
check 0 "$(stat access_logs.open_telemetry_access_log.logs_dropped)" "no OTLP log records dropped"

echo
echo "passed: $pass  failed: $fail"
[ "$fail" -eq 0 ]
