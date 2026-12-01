#!/usr/bin/env bash
# Tests for deploy/hk-cli-follow against fake gh, ssh and hk-cli-sync.
# The served revision comes from a fake healthz over fake ssh, the tag and
# release lookups from fake gh fixtures, and the sync itself is a fake
# hk-cli-sync that records its invocation and exit code. The local CLI is a
# fake $HOME/.local/bin/handoffkeep.
#
#   bash deploy/test-hk-cli-follow.sh
set -uo pipefail

# A caller's serving-host and follower settings must not leak into the cases.
unset HK_CLI_SERVER HK_CLI_SERVER_HEALTH HK_CLI_NCP HK_CLI_NCP_HEALTH \
	HK_CLI_FOLLOW HK_CLI_FOLLOW_ENV HK_CLI_FOLLOW_STATE_DIR HK_CLI_SYNC \
	HK_CLI_REPO HK_CLI_HOSTS XDG_CONFIG_HOME XDG_STATE_HOME

HERE=$(cd "$(dirname "$0")" && pwd)
SCRIPT="$HERE/hk-cli-follow"
ROOT=$(mktemp -d)
trap 'rm -rf "$ROOT"' EXIT
FAILS=0 PASSES=0

SERVED=3333333333333333333333333333333333333333
OTHER=4444444444444444444444444444444444444444
TAG=v0.0.600
OLDTAG=v0.0.599

# --- fake tools -------------------------------------------------------------

write_fakes() {
	mkdir -p "$FIX/bin"
	cat >"$FIX/bin/gh" <<'EOF'
#!/usr/bin/env bash
echo "gh $*" >>"$FIX/calls"
[[ ! -f $FIX/gh_fail ]] || exit 1
case "$1" in
api)
	[[ -f $FIX/gh_tags.json ]] && cat "$FIX/gh_tags.json" || exit 1
	;;
release)
	# release view <tag> --repo <repo> --json isDraft,assets
	tag=$3
	[[ -f "$FIX/release_view_$tag.json" ]] && cat "$FIX/release_view_$tag.json" || exit 1
	;;
esac
EOF
	cat >"$FIX/bin/ssh" <<'EOF'
#!/usr/bin/env bash
# Records the call; a host named in $FIX/unreachable is unreachable, and a
# curl/healthz command answers with the fake healthz fixture.
args=()
while [[ $# -gt 0 ]]; do
	case $1 in
	-o) shift 2 ;;
	-*) shift ;;
	*) args+=("$1"); shift ;;
	esac
done
host=${args[0]}
cmd=${args[1]:-}
echo "ssh $host $cmd" >>"$FIX/calls"
grep -qxF "$host" "$FIX/unreachable" 2>/dev/null && exit 255
case "$cmd" in
*curl* | *healthz*) cat "$FIX/server_healthz" 2>/dev/null ;;
esac
exit 0
EOF
	cat >"$FIX/bin/hk-cli-sync" <<'EOF'
#!/usr/bin/env bash
# Records the invocation and the HK_CLI_HOSTS it inherited; exits with the
# rc in $FIX/sync_rc (default 0). On success — or whenever $FIX/stamp_local
# exists, like a sync that installed the local CLI before a later host
# failed — it stamps the local CLI with the tag it was asked to install.
echo "hk-cli-sync $* HK_CLI_HOSTS=${HK_CLI_HOSTS:-unset}" >>"$FIX/calls"
rc=$(cat "$FIX/sync_rc" 2>/dev/null || echo 0)
if [[ -f $FIX/stamp_local || $rc == 0 ]]; then
	printf '#!/usr/bin/env bash\necho "handoffkeep rev=x time=x modified=false module=x go=x release=%s"\n' "$1" >"$HOME/.local/bin/handoffkeep"
	chmod +x "$HOME/.local/bin/handoffkeep"
fi
uh=$(cat "$FIX/unreachable_hosts" 2>/dev/null || echo none)
echo "summary tag=$1 installed=0 skipped=0 unreachable=$uh failed=none"
exit "$rc"
EOF
	chmod +x "$FIX/bin/gh" "$FIX/bin/ssh" "$FIX/bin/hk-cli-sync"
}

# release_view <tag> [ready|draft|partial]: the `gh release view --json
# isDraft,assets` payload for one tag.
release_view() {
	local assets
	case "${2:-ready}" in
	ready) assets='"isDraft":false,"assets":[{"name":"SHA256SUMS"},{"name":"handoffkeep_darwin_amd64"},{"name":"handoffkeep_darwin_arm64"},{"name":"handoffkeep_linux_amd64"},{"name":"handoffkeep_linux_arm64"}]' ;;
	draft) assets='"isDraft":true,"assets":[{"name":"SHA256SUMS"},{"name":"handoffkeep_darwin_amd64"},{"name":"handoffkeep_darwin_arm64"},{"name":"handoffkeep_linux_amd64"},{"name":"handoffkeep_linux_arm64"}]' ;;
	partial) assets='"isDraft":false,"assets":[{"name":"SHA256SUMS"},{"name":"handoffkeep_darwin_amd64"},{"name":"handoffkeep_darwin_arm64"},{"name":"handoffkeep_linux_amd64"}]' ;;
	esac
	printf '{%s}\n' "$assets" >"$FIX/release_view_$1.json"
}

# version_local <release>: the local CLI reports this release=.
version_local() {
	printf '#!/usr/bin/env bash\necho "handoffkeep rev=%s time=x modified=false module=x go=x release=%s"\n' "$OTHER" "$1" >"$FIX/home/.local/bin/handoffkeep"
	chmod +x "$FIX/home/.local/bin/handoffkeep"
}

# green: the served sha carries TAG (and a non-v deploy tag that must be
# filtered out); OLDTAG and v0.0.598 point elsewhere; the release is ready;
# the local CLI is one release behind.
green() {
	cat >"$FIX/gh_tags.json" <<EOF
[{"name":"$TAG","commit":{"sha":"$SERVED"}},{"name":"deploy","commit":{"sha":"$SERVED"}},{"name":"$OLDTAG","commit":{"sha":"$OTHER"}},{"name":"v0.0.598","commit":{"sha":"$OTHER"}}]
EOF
	release_view "$TAG"
	printf '{"vcs_revision":"%s"}' "$SERVED" >"$FIX/server_healthz"
	version_local "$OLDTAG"
}

# setup: a fresh fixture directory for one case.
setup() {
	FIX="$ROOT/case$((PASSES + FAILS))"
	mkdir -p "$FIX/bin" "$FIX/home/.local/bin" "$FIX/state"
	: >"$FIX/calls"
	write_fakes
	green
}

# run: run the script with the fakes first on PATH; sets RC. Output
# accumulates so multi-tick cases can count lines across runs.
run() {
	(
		export FIX HOME="$FIX/home" PATH="$FIX/bin:$PATH"
		export HK_CLI_FOLLOW_STATE_DIR="$FIX/state"
		export HK_CLI_FOLLOW_ENV="$FIX/env"
		export HK_CLI_FOLLOW="${HK_CLI_FOLLOW:-on}"
		export HK_CLI_SYNC="$FIX/bin/hk-cli-sync"
		bash "$SCRIPT"
	) >>"$FIX/out" 2>>"$FIX/err"
	RC=$?
}

check() { # <name> <cmd...>: pass when the command succeeds
	local name=$1
	shift
	if "$@"; then
		PASSES=$((PASSES + 1))
	else
		FAILS=$((FAILS + 1))
		echo "not ok: $name"
		echo "  stdout: $(tr '\n' '|' <"$FIX/out")"
		echo "  stderr: $(tr '\n' '|' <"$FIX/err")"
		echo "  calls:  $(tr '\n' '|' <"$FIX/calls")"
	fi
}

has() { grep -qF -- "$2" "$1"; }      # has <file> <text>
lacks() { ! grep -qF -- "$2" "$1"; }  # lacks <file> <text>
rc_is() { [[ "$RC" == "$1" ]]; }
first_release_view() { awk '/^gh release view / {print $4; exit}' "$1"; }

# --- cases ------------------------------------------------------------------

echo "== happy path: the served sha's tag syncs once; the next tick is silent"
setup
run
check "exit 0" rc_is 0
check "sync ran with the served tag" has "$FIX/calls" "hk-cli-sync $TAG"
check "deploy tag not used" lacks "$FIX/calls" "hk-cli-sync deploy"
check "synced line" has "$FIX/err" "hk_cli_follow.synced tag=$TAG rc=0"
check "done marker" grep -q 'state=done' "$FIX/state/done/$TAG"
run
check "second run exit 0" rc_is 0
check "sync still ran once" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 1
check "no second synced line" test "$(grep -c 'hk_cli_follow.synced' "$FIX/err")" -eq 1

echo "== numeric release order: major before minor"
setup
cat >"$FIX/gh_tags.json" <<EOF
[{"name":"v0.9.0","commit":{"sha":"$SERVED"}},{"name":"v1.0.0","commit":{"sha":"$SERVED"}}]
EOF
release_view v0.9.0
release_view v1.0.0
version_local v0.8.0
run
check "exit 0" rc_is 0
check "v1.0.0 tried first" test "$(first_release_view "$FIX/calls")" = v1.0.0
check "v1.0.0 synced" has "$FIX/calls" "hk-cli-sync v1.0.0"
check "v0.9.0 not synced" lacks "$FIX/calls" "hk-cli-sync v0.9.0"

echo "== numeric release order guard: minor 10 before minor 9"
setup
cat >"$FIX/gh_tags.json" <<EOF
[{"name":"v1.9.0","commit":{"sha":"$SERVED"}},{"name":"v1.10.0","commit":{"sha":"$SERVED"}}]
EOF
release_view v1.9.0
release_view v1.10.0
version_local v1.8.0
run
check "exit 0" rc_is 0
check "v1.10.0 tried first" test "$(first_release_view "$FIX/calls")" = v1.10.0
check "v1.10.0 synced" has "$FIX/calls" "hk-cli-sync v1.10.0"
check "v1.9.0 not synced" lacks "$FIX/calls" "hk-cli-sync v1.9.0"

echo "== invariant: an unsafe release is never retried (rc 3/4/5/7)"
for rc in 3 4 5 7; do
	setup
	echo "$rc" >"$FIX/sync_rc"
	run
	check "rc${rc}_first exit 0" rc_is 0
	check "rc${rc}_first sync_failed" has "$FIX/err" "hk_cli_follow.sync_failed tag=$TAG rc=$rc"
	check "rc${rc}_first refused marker" grep -q 'state=refused' "$FIX/state/terminal/$TAG"
	run
	check "rc${rc}_second exit 0" rc_is 0
	check "rc${rc}_second sync ran once" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 1
	check "rc${rc}_second logs nothing new" test "$(grep -c 'sync_failed' "$FIX/err")" -eq 1
done

echo "== invariant: one run at a time"
setup
mkdir -p "$FIX/state/lock.d"
run
check "fresh empty lock held" rc_is 0
check "locked line" has "$FIX/err" "hk_cli_follow.locked"
check "no gh call" lacks "$FIX/calls" "gh "
check "no sync call" lacks "$FIX/calls" "hk-cli-sync"
sleep 300 &
LOCKPID=$!
echo "$LOCKPID" >"$FIX/state/lock.d/pid"
run
check "live pid lock held" rc_is 0
check "still locked" has "$FIX/err" "hk_cli_follow.locked"
check "still no gh call" lacks "$FIX/calls" "gh "
kill "$LOCKPID" 2>/dev/null
wait "$LOCKPID" 2>/dev/null || true

echo "== invariant: rc 8 (a host failed) retries at most 3 times"
setup
echo 8 >"$FIX/sync_rc"
run
run
run
run
check "last run exit 0" rc_is 0
check "sync ran 3 times" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 3
check "three sync_failed lines" test "$(grep -c 'sync_failed' "$FIX/err")" -eq 3
check "one gave_up line" test "$(grep -c 'gave_up' "$FIX/err")" -eq 1
check "exhausted marker" grep -q 'state=exhausted' "$FIX/state/terminal/$TAG"

echo "== rc 6 (the server moved) retries at most 3 times"
setup
echo 6 >"$FIX/sync_rc"
run
run
run
run
check "sync ran 3 times" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 3
check "gave_up after the third" test "$(grep -c 'gave_up' "$FIX/err")" -eq 1
check "exhausted marker" grep -q 'state=exhausted' "$FIX/state/terminal/$TAG"

echo "== a partial install keeps its retry: local stamped, a host failed"
setup
: >"$FIX/stamp_local"
echo 8 >"$FIX/sync_rc"
run
check "first run exit 0" rc_is 0
check "first run sync_failed" has "$FIX/err" "hk_cli_follow.sync_failed tag=$TAG rc=8"
run
check "second run exit 0" rc_is 0
check "sync retried despite local at tag" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 2
run
check "third run retries again" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 3

 echo "== rc 0 with unreachable hosts is partial, not done"
setup
printf 'pi\n' >"$FIX/unreachable_hosts"
run
check "exit 0" rc_is 0
check "sync_partial line" has "$FIX/err" "hk_cli_follow.sync_partial tag=$TAG unreachable=pi"
check "no synced line" lacks "$FIX/err" "hk_cli_follow.synced"
check "no done marker" test ! -e "$FIX/state/done/$TAG"
check "attempt counted" test "$(cat "$FIX/state/attempts/$TAG")" -eq 1
run
check "retry ran" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 2
run
check "third partial gives up" test "$(grep -c 'gave_up' "$FIX/err")" -eq 1
check "exhausted marker" grep -q 'state=exhausted' "$FIX/state/terminal/$TAG"
run
check "exhausted tag not retried" test "$(grep -c '^hk-cli-sync ' "$FIX/calls")" -eq 3

 echo "== a rollback to an older served tag re-syncs"
setup
NEWTAG=v0.0.601
NEWSHA=5555555555555555555555555555555555555555
cat >"$FIX/gh_tags.json" <<EOF
[{"name":"$TAG","commit":{"sha":"$SERVED"}},{"name":"$NEWTAG","commit":{"sha":"$NEWSHA"}},{"name":"deploy","commit":{"sha":"$SERVED"}}]
EOF
release_view "$NEWTAG"
run
check "first tag synced" has "$FIX/calls" "hk-cli-sync $TAG "
printf '{"vcs_revision":"%s"}' "$NEWSHA" >"$FIX/server_healthz"
run
check "new tag synced" has "$FIX/calls" "hk-cli-sync $NEWTAG "
printf '{"vcs_revision":"%s"}' "$SERVED" >"$FIX/server_healthz"
run
check "rollback re-syncs the old tag" test "$(grep -c "^hk-cli-sync $TAG " "$FIX/calls")" -eq 2
check "rollback run exit 0" rc_is 0

 echo "== off means off: HK_CLI_FOLLOW=off in the env file"
setup
printf 'HK_CLI_FOLLOW=off\n' >"$FIX/env"
run
check "exit 0" rc_is 0
check "no gh/ssh/sync call" test ! -s "$FIX/calls"
check "no log line" test ! -s "$FIX/err"

echo "== off means off: HK_CLI_FOLLOW=off in the environment"
setup
HK_CLI_FOLLOW=off run
check "exit 0" rc_is 0
check "no gh/ssh/sync call" test ! -s "$FIX/calls"
check "no log line" test ! -s "$FIX/err"

echo "== no release for the served sha yet"
setup
rm "$FIX/release_view_$TAG.json"
run
check "exit 0" rc_is 0
check "no_release line" has "$FIX/err" "hk_cli_follow.no_release tag=$TAG"
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== no tag at all for the served sha"
setup
cat >"$FIX/gh_tags.json" <<EOF
[{"name":"$OLDTAG","commit":{"sha":"$OTHER"}}]
EOF
run
check "exit 0" rc_is 0
check "no_tag line" has "$FIX/err" "hk_cli_follow.no_tag sha=${SERVED:0:12}"
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== local already current: silent exit"
setup
version_local "$TAG"
run
check "exit 0" rc_is 0
check "no sync" lacks "$FIX/calls" "hk-cli-sync"
check "no log line" test ! -s "$FIX/err"

echo "== release pending: a draft release waits"
setup
release_view "$TAG" draft
run
check "exit 0" rc_is 0
check "release_pending line" has "$FIX/err" "hk_cli_follow.release_pending tag=$TAG"
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== release pending: assets still uploading wait"
setup
release_view "$TAG" partial
run
check "exit 0" rc_is 0
check "release_pending line" has "$FIX/err" "hk_cli_follow.release_pending tag=$TAG"
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== healthz unreadable: wait without touching gh"
setup
printf 'oci\n' >"$FIX/unreachable"
run
check "exit 0" rc_is 0
check "healthz_failed line" has "$FIX/err" "hk_cli_follow.healthz_failed server=oci"
check "no gh call" lacks "$FIX/calls" "gh "
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== a stale lock is broken"
setup
mkdir -p "$FIX/state/lock.d"
sleep 0.01 &
DEADPID=$!
wait "$DEADPID" 2>/dev/null || true
echo "$DEADPID" >"$FIX/state/lock.d/pid"
touch -t 202001010000 "$FIX/state/lock.d" "$FIX/state/lock.d/pid"
run
check "exit 0" rc_is 0
check "sync ran" has "$FIX/calls" "hk-cli-sync $TAG"
check "synced line" has "$FIX/err" "hk_cli_follow.synced tag=$TAG rc=0"

echo "== env file HK_CLI_* overrides reach hk-cli-sync"
setup
printf 'HK_CLI_HOSTS=custom:darwin_arm64\n' >"$FIX/env"
run
check "exit 0" rc_is 0
check "sync saw the env hosts" has "$FIX/calls" "hk-cli-sync $TAG HK_CLI_HOSTS=custom:darwin_arm64"

echo "== gh api failure waits for the next tick"
setup
: >"$FIX/gh_fail"
run
check "exit 0" rc_is 0
check "tag_lookup_failed line" has "$FIX/err" "hk_cli_follow.tag_lookup_failed"
check "no sync" lacks "$FIX/calls" "hk-cli-sync"

echo "== HK_CLI_NCP names the serving host like hk-cli-sync"
setup
printf 'HK_CLI_NCP=legacy\n' >"$FIX/env"
run
check "exit 0" rc_is 0
check "healthz read from legacy" has "$FIX/calls" "ssh legacy curl -fsS --max-time 15 http://127.0.0.1:8800/healthz"
check "sync ran" has "$FIX/calls" "hk-cli-sync $TAG"

echo "== stale HK_CLI_NCP=ncp falls back to oci and the default healthz"
setup
printf 'HK_CLI_NCP=ncp\nHK_CLI_NCP_HEALTH=http://127.0.0.1:9999/healthz\n' >"$FIX/env"
run
check "exit 0" rc_is 0
check "healthz read from oci default" has "$FIX/calls" "ssh oci curl -fsS --max-time 15 http://127.0.0.1:8800/healthz"
check "legacy healthz not used" lacks "$FIX/calls" "9999"

echo "== the plist parses"
check "plist is a valid plist" python3 -c 'import plistlib,sys; plistlib.load(open(sys.argv[1],"rb"))' "$HERE/hk-cli-follow.plist"

echo
echo "passed: $PASSES  failed: $FAILS"
[[ "$FAILS" -eq 0 ]]
