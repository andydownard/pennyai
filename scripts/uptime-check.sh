#!/bin/bash
# Probe one health URL and report what the probe saw. It decides nothing else.
#
#   scripts/uptime-check.sh URL
#
# Prints two lines, and appends the same two lines to $GITHUB_OUTPUT when that is set:
#
#   status=up|blocked|down
#   http_code=NNN                 (000 when curl got no answer)
#
#   up       HTTP 200.
#   blocked  HTTP 403 or 429 carrying a Cloudflare header (cf-mitigated, or server: cloudflare),
#            or a 403, 429 or 503 whose body is Cloudflare's challenge page ("Attention
#            Required! | Cloudflare", "Just a moment...", _cf_chl_opt, cf-chl-). The generic
#            /cdn-cgi/challenge-platform/ script alone is not enough: Cloudflare adds it to ordinary pages.
#            Cloudflare serves its challenge to GitHub's runners, so this says nothing about the
#            app: its health is unknown, which is not an outage.
#   down     Everything else: no answer (000, a timeout), any 5xx (52x are Cloudflare's own
#            origin errors), any other 4xx, a redirect, and a 403 or 429 the origin sent itself.
#
# The exit status is 0 whatever the probe saw, because the workflow decides what to do about it.
# The one exception is a missing URL, a mistake in the caller, which exits 2.
#
# UPTIME_BYPASS_TOKEN, when set and not empty, is sent as the X-Uptime-Token header so that a
# Cloudflare skip rule can let the monitor through. It is never printed.
set -u

URL="${1:-}"
if [ -z "$URL" ]; then
  echo "usage: uptime-check.sh URL" >&2
  exit 2
fi

WORK="$(mktemp -d)" || { echo "uptime-check: cannot make a temporary directory" >&2; exit 2; }
trap 'rm -rf "$WORK"' EXIT
BODY="$WORK/body"
HEADERS="$WORK/headers"

ARGS=(-s -S --max-time 10 -o "$BODY" -D "$HEADERS" -w '%{http_code}')
if [ -n "${UPTIME_BYPASS_TOKEN:-}" ]; then
  ARGS+=(-H "X-Uptime-Token: ${UPTIME_BYPASS_TOKEN}")
fi

# curl prints 000 when it got no answer and exits non-zero (28 on a timeout); neither stops us.
HTTP_CODE="$(curl "${ARGS[@]}" "$URL")"
case "$HTTP_CODE" in
  [0-9][0-9][0-9]) ;;
  *) HTTP_CODE=000 ;;
esac

# Anything Cloudflare answers itself carries cf-mitigated (a challenge) or server: cloudflare
# (older edges say cloudflare-nginx).
from_cloudflare() {
  grep -qiE '^(cf-mitigated:|server:[[:space:]]*cloudflare)' "$HEADERS" 2>/dev/null
}

# Cloudflare's challenge page, known by its body even when the headers above are missing.
challenge_page() {
  grep -qiE 'Attention Required! \| Cloudflare|<title>Just a moment\.\.\.</title>|_cf_chl_opt|cf-chl-' "$BODY" 2>/dev/null
}

case "$HTTP_CODE" in
  200) STATUS=up ;;
  403|429)
    if from_cloudflare || challenge_page; then STATUS=blocked; else STATUS=down; fi
    ;;
  503)
    if challenge_page; then STATUS=blocked; else STATUS=down; fi
    ;;
  *) STATUS=down ;;
esac

case "$STATUS" in
  up) echo "$URL answered HTTP $HTTP_CODE: healthy" ;;
  blocked) echo "$URL answered HTTP $HTTP_CODE from Cloudflare: it blocked this check, so the app's health is unknown" ;;
  *)
    if [ "$HTTP_CODE" = 000 ]; then
      echo "$URL gave no answer"
    else
      echo "$URL answered HTTP $HTTP_CODE: unhealthy"
    fi
    ;;
esac
# A short look at the answer helps when it is not healthy; a Cloudflare challenge page is noise.
if [ "$STATUS" != blocked ] && [ -s "$BODY" ]; then
  printf 'response: '
  head -c 300 "$BODY" | tr -d '\r' | tr '\n' ' '
  echo
fi

echo "status=$STATUS"
echo "http_code=$HTTP_CODE"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "status=$STATUS"
    echo "http_code=$HTTP_CODE"
  } >> "$GITHUB_OUTPUT"
fi
exit 0
