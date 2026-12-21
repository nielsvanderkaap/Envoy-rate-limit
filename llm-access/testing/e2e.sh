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

ALICE=$(token chat-app alice)
BOB=$(token chat-app bob)
CAROL=$(token chat-app carol)
BATCH=$(token batch-app svc-1)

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
check 00000000-0000-0000-0000-00000000a001 "$(hdr x-backend-saw-bucket)" "alice mapped to the team-a bucket"

echo "== API keys"
resp=$(curl -s -w '\n%{http_code}' -X POST "$GW/v1/api-keys" -H "authorization: Bearer $ALICE" -H 'content-type: application/json' -d '{"name":"laptop","expires_in_days":30}')
check 201 "$(printf '%s' "$resp" | tail -1)" "alice creates an API key"
KEY=$(printf '%s' "$resp" | head -1 | sed -E 's/.*"key":"([^"]+)".*/\1/')
KEY_ID=$(printf '%s' "$resp" | head -1 | sed -E 's/.*"id":"([^"]+)".*/\1/')
case "$KEY" in GW_*) check yes yes "key starts with GW_";; *) check yes "no ($KEY)" "key starts with GW_";; esac
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW/v1/api-keys" -H "authorization: Bearer $KEY" -d '{"name":"x"}')
check 401 "$code" "an API key cannot create API keys"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/v1/api-keys" -H "x-gw-subject: alice" -H "x-gw-bucket: 00000000-0000-0000-0000-00000000a001" -H "x-gw-auth-method: oauth2")
check 401 "$code" "forged x-gw-* headers without a token"

echo "== Shared token budget: team-a has 1000 tokens/month on gpt-4o"
chat 200 "API key as Bearer, 300 tokens"  gpt-4o 300 -H "authorization: Bearer $KEY"
check false "$(hdr x-backend-saw-authorization)" "backend received no API key"
chat 401 "API key in x-api-key is refused"  gpt-4o 300 -H "x-api-key: $KEY"
chat 401 "API key with lowercase gw_ prefix" gpt-4o 300 -H "authorization: Bearer gw_${KEY#GW_}"
chat 200 "API key, lowercase bearer, 300"  gpt-4o 300 -H "authorization: bearer $KEY"
chat 200 "bob (same bucket) via OAuth2"   gpt-4o 300 -H "authorization: Bearer $BOB"
chat 429 "bucket over its token budget"   gpt-4o 300 -H "authorization: Bearer $ALICE"
chat 429 "...also for the API key"        gpt-4o 1   -H "authorization: Bearer $KEY"
chat 200 "other model uses the '*' limits" gpt-4.1 10 -H "authorization: Bearer $ALICE"

echo "== Request limit: carol gets a personal bucket, 5 requests/month on gpt-4o"
for i in 1 2 3 4 5; do chat 200 "carol call $i" gpt-4o 1 -H "authorization: Bearer $CAROL"; done
chat 429 "carol call 6"                   gpt-4o 1 -H "authorization: Bearer $CAROL"
# The window is the calendar month: the reset is the 1st of next month, 00:00 UTC.
reset=$(hdr x-ratelimit-reset)
want=$(( $(date -u -d "$(date -u +%Y-%m-01) +1 month" +%s) - $(date -u +%s) ))
diff=$(( ${reset:-0} - want )); diff=${diff#-}
check yes "$([ "$diff" -le 5 ] && echo yes || echo "no (reset=$reset, expected ~$want)")" "limit resets at the start of next month"

echo "== List and revoke"
list=$(curl -s "$GW/v1/api-keys" -H "authorization: Bearer $ALICE")
case "$list" in *"$KEY_ID"*) check yes yes "alice lists her key";; *) check yes no "alice lists her key";; esac
case "$list" in *"$KEY"*) check no yes "list does not reveal the key";; *) check no no "list does not reveal the key";; esac
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW/v1/api-keys/$KEY_ID" -H "authorization: Bearer $BOB")
check 404 "$code" "bob cannot revoke alice's key"
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW/v1/api-keys/$KEY_ID" -H "authorization: Bearer $ALICE")
check 204 "$code" "alice revokes her key"
sleep 2.5   # CACHE_TTL in the test stack
chat 401 "revoked key is rejected"        gpt-4.1 1 -H "authorization: Bearer $KEY"

echo "== Access logs (OTLP)"
sleep 1   # the last request's record is written when its stream completes
stats=$(curl -s localhost:9901/stats)
stat() { printf '%s\n' "$stats" | grep "^$1: " | cut -d' ' -f2; }
check "$(stat http.llm.downstream_rq_completed)" "$(stat access_logs.open_telemetry_access_log.logs_written)" "every request produced an OTLP log record"
check 0 "$(stat access_logs.open_telemetry_access_log.logs_dropped)" "no OTLP log records dropped"

echo
echo "passed: $pass  failed: $fail"
[ "$fail" -eq 0 ]
