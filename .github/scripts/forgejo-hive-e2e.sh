#!/usr/bin/env bash
# Forgejo-only hive lane (hivecommons/hive#20414): seed a throwaway Forgejo
# with a PRIVATE repo and run TestForgejoHiveLane (src/cmd/hive, build tag
# forgejo_hive_e2e) against it. Run by .github/workflows/forgejo-hive-e2e.yml.
#
# Forgejo 17 runs behind an https edge (nginx) with a private CA, because the
# clone relay sends its token over https only. The same edge publishes the
# key list made by `hive forge key-list` under its own name, which is the
# forgejo.integration issuer Forgejo checks the minted JWTs against (the
# pattern of forgejwt/testdata/forgejo-live.sh in hivecommons/crux).
#
#   FORGEJO_IMAGE  Forgejo 17 image (authorized integrations need 17)
#   NGINX_IMAGE    nginx image for the https edge
#   FJHIVE_PORT    loopback port of the edge (default 8443)
#
# Needs docker, go, jq, openssl, python3 and git on PATH, and sudo when
# /var/run/hive-metrics (the agents' request queues) is not writable. Every
# container and the network carry the fjhive-e2e- prefix and are removed on
# exit; on failure the Forgejo and edge logs are printed.
set -euo pipefail

FORGEJO_IMAGE=${FORGEJO_IMAGE:?set FORGEJO_IMAGE to a Forgejo 17 image}
NGINX_IMAGE=${NGINX_IMAGE:?set NGINX_IMAGE to an nginx image}
PORT=${FJHIVE_PORT:-8443}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
SRC=$ROOT/src
NET=fjhive-e2e-net FJ=fjhive-e2e-forgejo EDGE=fjhive-e2e-edge
ISSUER=https://$EDGE
URL=https://localhost:$PORT
OWNER=hive-e2e REPO=e2e REVIEWER=hive-e2e-reviewer PR_BRANCH=e2e-pr
CHECK_CONTEXT=e2e/seed
MERGE_LABEL=lgtm
REVIEW_BODY="E2E seeded review"
COMMENT_BODY="E2E seeded PR comment"
QUEUES=/var/run/hive-metrics
STATE=$(mktemp -d)

cleanup() {
	rc=$?
	if [ "$rc" -ne 0 ]; then
		for c in "$FJ" "$EDGE"; do
			echo "--- $c logs" >&2
			docker logs "$c" 2>&1 | tail -100 >&2 || true
		done
	fi
	docker rm -f -v "$FJ" "$EDGE" >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
	rm -rf "$STATE"
}
trap cleanup EXIT

mask() {
	if [ "${GITHUB_ACTIONS:-}" = true ]; then echo "::add-mask::$1"; fi
}

# codeberg.org's registry has returned transient 503s on the Forgejo image
# pull (hivecommons/hive#22161); retry with backoff instead of failing the
# whole lane on one flaky pull.
pull_with_retry() {
	local image=$1 attempt=1 max=6 delay=5
	until docker pull "$image"; do
		if [ "$attempt" -ge "$max" ]; then
			echo "::error::docker pull $image failed after $max attempts" >&2
			return 1
		fi
		echo "docker pull $image failed (attempt $attempt/$max); retrying in ${delay}s" >&2
		sleep "$delay"
		attempt=$((attempt + 1))
		delay=$((delay * 2))
	done
}

# The agents' request queues live where the spoke keeps them. The lane runs
# the relay and the agent tools as one unprivileged user, so that user owns
# the directory, as the hive does on a spoke.
if [ ! -w "$QUEUES" ]; then
	sudo mkdir -p "$QUEUES"
	sudo chown "$(id -u):$(id -g)" "$QUEUES"
fi

# PKI: one private CA, one edge certificate for the key list name and for
# the loopback name the hive and git use.
mkdir -p "$STATE/pki" "$STATE/www"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$STATE/pki/ca.key" -out "$STATE/pki/ca.crt" \
	-days 1 -subj /CN=fjhive-e2e-ca 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout "$STATE/pki/srv.key" -out "$STATE/pki/srv.csr" \
	-subj "/CN=$EDGE" 2>/dev/null
openssl x509 -req -in "$STATE/pki/srv.csr" -CA "$STATE/pki/ca.crt" -CAkey "$STATE/pki/ca.key" \
	-CAcreateserial -out "$STATE/pki/srv.crt" -days 1 \
	-extfile <(printf 'subjectAltName=DNS:%s,DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth' "$EDGE") 2>/dev/null
pull_with_retry "$FORGEJO_IMAGE"
docker run --rm --entrypoint cat "$FORGEJO_IMAGE" /etc/ssl/certs/ca-certificates.crt >"$STATE/pki/bundle.pem"
cat "$STATE/pki/ca.crt" >>"$STATE/pki/bundle.pem"
cat /etc/ssl/certs/ca-certificates.crt "$STATE/pki/ca.crt" >"$STATE/host-bundle.pem"
chmod 644 "$STATE/pki/"*
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$STATE/jwt-signing.pem" 2>/dev/null
chmod 600 "$STATE/jwt-signing.pem"
(cd "$SRC" && go run ./cmd/hive forge key-list --issuer "$ISSUER" --key "$STATE/jwt-signing.pem" --out "$STATE/www")

docker network create "$NET" >/dev/null
docker run -d --name "$FJ" --network "$NET" -v "$STATE/pki:/pki:ro" \
	-e USER_UID=1000 -e USER_GID=1000 \
	-e FORGEJO__database__DB_TYPE=sqlite3 -e FORGEJO__security__INSTALL_LOCK=true \
	-e FORGEJO__server__ROOT_URL="$URL/" -e FORGEJO__server__DISABLE_SSH=true \
	-e FORGEJO__service__DISABLE_REGISTRATION=true \
	-e FORGEJO__repository__DEFAULT_BRANCH=main -e SSL_CERT_FILE=/pki/bundle.pem \
	-e FORGEJO__authorized_integration__ALLOWED_DOMAINS="$EDGE" \
	-e FORGEJO__authorized_integration__ALLOW_LOCALNETWORKS=false \
	"$FORGEJO_IMAGE" >/dev/null
fj() { docker exec -u git "$FJ" forgejo "$@"; }
healthy=false
for _ in $(seq 90); do
	if docker exec "$FJ" curl -sf http://localhost:3000/api/healthz >/dev/null 2>&1; then
		healthy=true
		break
	fi
	sleep 2
done
if [ "$healthy" != true ]; then
	echo "::error::Forgejo did not become healthy within 3 minutes" >&2
	exit 1
fi
echo "forgejo: $(fj --version)"

# The edge: the key list on 443 (the issuer), Forgejo on 8443.
cat >"$STATE/nginx.conf" <<'EOF'
server {
  listen 443 ssl;
  ssl_certificate /pki/srv.crt;
  ssl_certificate_key /pki/srv.key;
  root /srv;
  location / { default_type application/json; }
}
server {
  listen 8443 ssl;
  ssl_certificate /pki/srv.crt;
  ssl_certificate_key /pki/srv.key;
  client_max_body_size 0;
  location / {
    proxy_pass http://fjhive-e2e-forgejo:3000;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_buffering off;
    proxy_request_buffering off;
  }
}
EOF
docker run -d --name "$EDGE" --network "$NET" -p "127.0.0.1:$PORT:8443" \
	-v "$STATE/www:/srv:ro" -v "$STATE/pki:/pki:ro" \
	-v "$STATE/nginx.conf:/etc/nginx/conf.d/default.conf:ro" "$NGINX_IMAGE" >/dev/null
edge=false
for _ in $(seq 30); do
	if curl -sf --cacert "$STATE/pki/ca.crt" "$URL/api/healthz" >/dev/null 2>&1; then
		edge=true
		break
	fi
	sleep 1
done
if [ "$edge" != true ]; then
	echo "::error::the https edge did not answer at $URL within 30s" >&2
	exit 1
fi

# Seed: an admin that owns a PRIVATE repo with an issue and a PR. The PR has a
# commit status, a comment, a review by a second user and the automerge label
# that second user (a writer who is not the author) added, so the Forgejo
# automerge sweep takes it up and dashboard-hold can show the hold refuse it.
fj admin user create --admin --username "$OWNER" --password "Adm1n-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
	--email "$OWNER@example.invalid" --must-change-password=false >/dev/null
fj admin user create --username "$REVIEWER" --password "Rev-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
	--email "$REVIEWER@example.invalid" --must-change-password=false >/dev/null
TOKEN=$(fj admin user generate-access-token --username "$OWNER" --token-name hive --scopes all --raw)
mask "$TOKEN"
RTOKEN=$(fj admin user generate-access-token --username "$REVIEWER" --token-name review --scopes all --raw)
mask "$RTOKEN"
api() { # token method path [json]: one API call inside the Forgejo container, prints the body
	docker exec "$FJ" curl -sf -H "Authorization: token $1" -H 'Content-Type: application/json' \
		-X "$2" "http://localhost:3000/api/v1$3" ${4:+-d "$4"}
}
R=/repos/$OWNER/$REPO
api "$TOKEN" POST /user/repos \
	"$(jq -nc --arg n "$REPO" '{name:$n,private:true,auto_init:true,default_branch:"main",readme:"Default"}')" >/dev/null
[ "$(api "$TOKEN" GET "$R" | jq -r .private)" = true ] || { echo "the seeded repo is not private" >&2; exit 1; }
ISSUE=$(api "$TOKEN" POST "$R/issues" '{"title":"E2E issue","body":"Seeded by the Forgejo hive e2e lane."}' | jq -r .number)
api "$TOKEN" POST "$R/contents/e2e.txt" \
	"$(jq -nc --arg b "$PR_BRANCH" --arg c "$(printf 'seeded\n' | base64)" '{content:$c,message:"e2e: seed the PR change",branch:"main",new_branch:$b}')" >/dev/null
PR=$(api "$TOKEN" POST "$R/pulls" \
	"$(jq -nc --arg b "$PR_BRANCH" --arg body "Seeded PR. Fixes #$ISSUE" '{head:$b,base:"main",title:"E2E PR",body:$body}')" | jq -r .number)
PR_HEAD=$(api "$TOKEN" GET "$R/pulls/$PR" | jq -r .head.sha)
MAIN_SHA=$(api "$TOKEN" GET "$R/branches/main" | jq -r .commit.id)
api "$TOKEN" POST "$R/statuses/$PR_HEAD" \
	"$(jq -nc --arg c "$CHECK_CONTEXT" '{state:"success",context:$c,description:"seeded",target_url:"https://ci.example.invalid/e2e"}')" >/dev/null
api "$TOKEN" POST "$R/issues/$PR/comments" "$(jq -nc --arg b "$COMMENT_BODY" '{body:$b}')" >/dev/null
api "$TOKEN" PUT "$R/collaborators/$REVIEWER" '{"permission":"write"}' >/dev/null
api "$RTOKEN" POST "$R/pulls/$PR/reviews" "$(jq -nc --arg b "$REVIEW_BODY" '{event:"COMMENT",body:$b}')" >/dev/null
MERGE_LABEL_ID=$(api "$TOKEN" POST "$R/labels" "$(jq -nc --arg n "$MERGE_LABEL" '{name:$n,color:"#0e8a16"}')" | jq -r .id)
for v in ISSUE PR PR_HEAD MAIN_SHA MERGE_LABEL_ID; do
	case "${!v}" in "" | null) echo "seeding left $v empty" >&2; exit 1 ;; esac
done
api "$RTOKEN" POST "$R/issues/$PR/labels" "$(jq -nc --argjson id "$MERGE_LABEL_ID" '{labels:[$id]}')" >/dev/null
echo "seeded private $OWNER/$REPO: issue #$ISSUE, PR #$PR (head $PR_HEAD, label $MERGE_LABEL), main $MAIN_SHA"

# The contributor tier's authorized integration: clone and push relays mint
# a one-hour JWT for it, never the long-lived token.
fj admin user create-authorized-integration --username "$OWNER" --name hive-contributor --issuer "$ISSUER" \
	--scope write:repository --repo "$OWNER/$REPO" >"$STATE/contributor.json"
AUDIENCE=$(sed -n 's/^ *"audience": *"\([^"]*\)".*/\1/p' "$STATE/contributor.json")
[ -n "$AUDIENCE" ] || { echo "no audience in the integration output" >&2; cat "$STATE/contributor.json" >&2; exit 1; }

# Two contributors with their own Forgejo users (forgejo.integration.
# contributor_identities, #21072), each a write collaborator with one
# integration limited to the repo, created as forge-app-setup.md documents:
# repository and issue scopes only (Forgejo refuses read:user on an
# integration limited to repositories) and the hive:relay-contributor claim.
# The canary is the private probe repository both users can write to and no
# contributor integration lists. Two more integrations must be refused: one
# not limited to the repo, and one created for the hive's own user.
CONTRIB_A=hive-e2e-alice CONTRIB_B=hive-e2e-bob CANARY=e2e-canary
CONTRIB_SCOPES=write:repository,read:issue
api "$TOKEN" POST /user/repos \
	"$(jq -nc --arg n "$CANARY" '{name:$n,private:true,auto_init:true,default_branch:"main"}')" >/dev/null
for u in "$CONTRIB_A" "$CONTRIB_B"; do
	fj admin user create --username "$u" --password "Ctb-$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
		--email "$u@example.invalid" --must-change-password=false >/dev/null
	api "$TOKEN" PUT "$R/collaborators/$u" '{"permission":"write"}' >/dev/null
	api "$TOKEN" PUT "/repos/$OWNER/$CANARY/collaborators/$u" '{"permission":"write"}' >/dev/null
done
integration() { # name user create-authorized-integration args...: prints the new integration's audience
	local name=$1 user=$2 aud
	shift 2
	fj admin user create-authorized-integration --username "$user" --name "$name" --issuer "$ISSUER" \
		--claim-eq sub=hive:relay-contributor "$@" >"$STATE/$name.json"
	aud=$(sed -n 's/^ *"audience": *"\([^"]*\)".*/\1/p' "$STATE/$name.json")
	[ -n "$aud" ] || { echo "no audience in the $name integration output" >&2; cat "$STATE/$name.json" >&2; exit 1; }
	echo "$aud"
}
AUD_A=$(integration hive-contributor-a "$CONTRIB_A" --scope "$CONTRIB_SCOPES" --repo "$OWNER/$REPO")
AUD_B=$(integration hive-contributor-b "$CONTRIB_B" --scope "$CONTRIB_SCOPES" --repo "$OWNER/$REPO")
AUD_WIDE=$(integration hive-contributor-wide "$CONTRIB_A" --scope "$CONTRIB_SCOPES,read:user")
AUD_HIVE=$(integration hive-contributor-hive "$OWNER" --scope "$CONTRIB_SCOPES" --repo "$OWNER/$REPO")

cd "$SRC"
FORGEJO_TOKEN="$TOKEN" SSL_CERT_FILE="$STATE/host-bundle.pem" GIT_SSL_CAINFO="$STATE/host-bundle.pem" \
	FJHIVE_URL="$URL" FJHIVE_OWNER="$OWNER" FJHIVE_REPO="$REPO" FJHIVE_ISSUE="$ISSUE" FJHIVE_PR="$PR" \
	FJHIVE_PR_HEAD="$PR_HEAD" FJHIVE_PR_BRANCH="$PR_BRANCH" FJHIVE_MAIN_SHA="$MAIN_SHA" \
	FJHIVE_REVIEWER="$REVIEWER" FJHIVE_REVIEW_BODY="$REVIEW_BODY" FJHIVE_COMMENT_BODY="$COMMENT_BODY" \
	FJHIVE_CHECK_CONTEXT="$CHECK_CONTEXT" FJHIVE_MERGE_LABEL="$MERGE_LABEL" FJHIVE_JWT_ISSUER="$ISSUER" FJHIVE_JWT_KEY="$STATE/jwt-signing.pem" \
	FJHIVE_JWT_AUDIENCE="$AUDIENCE" FJHIVE_BIN="$ROOT/bin" \
	FJHIVE_CONTRIB_A_LOGIN="$CONTRIB_A" FJHIVE_CONTRIB_A_AUDIENCE="$AUD_A" \
	FJHIVE_CONTRIB_B_LOGIN="$CONTRIB_B" FJHIVE_CONTRIB_B_AUDIENCE="$AUD_B" \
	FJHIVE_CONTRIB_WIDE_AUDIENCE="$AUD_WIDE" FJHIVE_CONTRIB_HIVE_AUDIENCE="$AUD_HIVE" FJHIVE_PROBE_REPO="$OWNER/$CANARY" \
	go test -tags forgejo_hive_e2e -run '^TestForgejoHiveLane$' -count=1 -v -timeout 30m ./cmd/hive
