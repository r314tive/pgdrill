#!/usr/bin/env bash
set -Eeuo pipefail
umask 077
trap 'printf "Scheduling case %s failed at line %s\n" "${label:-setup}" "$LINENO" >&2' ERR
unit=pgdrill-cluster-a.service
timer=pgdrill-cluster-a.timer
out=/var/lib/pgdrill/scheduling-evidence
report=/var/lib/pgdrill/reports/cluster-a/current.json
config=/etc/pgdrill/cluster-a.yaml
input=/opt/schedule-input
install -d -m 0700 "$out"
test ! -e "$out/history.json"
engine() { runuser -u pgdrill -- /usr/local/bin/pgdrill "$@"; }
count() { engine history list -store /var/lib/pgdrill/history -limit 100 -format json | jq '.attempts | length'; }
begin() {
  label=$1
  cursor=$(journalctl -n 1 -o json --no-pager | jq -r '.__CURSOR')
  test -n "$cursor"
  printf 'Case: %s\n' "$label"
}
collect() {
  journalctl --sync
  journalctl -u "$unit" --after-cursor="$cursor" -o json --no-pager >"$out/$label.journal.jsonl"
  systemctl show "$unit" -p ActiveState -p SubState -p Result -p ExecMainStatus -p InvocationID -p ExecMainStartTimestamp -p ExecMainExitTimestamp >"$out/$label.service.txt"
  jq -s -e '[.[] | ._SYSTEMD_INVOCATION_ID // empty] | unique | length == 1' "$out/$label.journal.jsonl" >/dev/null
}
saved_report() {
  cp "$report" "$out/$label.report.json"
  engine report show "$report" >"$out/$label.report.txt"
  run=$(jq -r .id "$report")
  attempt=$(jq -r .attempt_id "$report")
  engine history show -store /var/lib/pgdrill/history -attempt-id "$attempt" "$run" >"$out/$label.history.txt"
  jq -s -e --arg run "$run" 'any(.[]; (.MESSAGE // "") | contains($run))' "$out/$label.journal.jsonl" >/dev/null
  test ! -e /var/lib/pgdrill/work/cluster-a
  if pgrep -u pgdrill -x postgres; then
    echo 'PostgreSQL remained after cleanup' >&2
    exit 1
  fi
}
passed() {
  saved_report
  jq -e '.status == "passed" and (.policy_evaluation.verdicts | length == 5 and all(.[]; .status == "passed"))' "$report" >/dev/null
}
aborted() {
  saved_report
  jq -e '.status == "aborted" and any(.policy_evaluation.verdicts[]; .assertion == "cleanup" and .status == "passed")' "$report" >/dev/null
  jq -e 'any(.checks[]; .name == "slow_probe" and .probe == "sql" and .status == "failed" and .message == "canceled")' "$report" >/dev/null
}
restore_config() { install -o root -g pgdrill -m 0640 "$input/cluster-a.json" "$config"; }
slow_config() {
  jq '.probes += [{"type":"sql","name":"slow_probe","query":"select true from pg_sleep(120)","expect_true":true,"timeout":"3m"}]' "$input/cluster-a.json" >"$config"
}
wait_slow() {
  for _ in $(seq 1 40); do
    if [[ "$(runuser -u pgdrill -- /usr/lib/postgresql/15/bin/psql -h 127.0.0.1 -p 55432 -U postgres -d postgres -XAtqc "select exists (select 1 from pg_stat_activity where query = 'select true from pg_sleep(120)' and state = 'active')" 2>/dev/null || true)" == t ]]; then
      return 0
    fi
    sleep 1
  done
  echo 'Slow SQL probe was not reached' >&2
  return 1
}
restore_config
begin first
systemctl start "$unit"
collect
passed
first_id=$attempt
begin second
systemctl start "$unit"
collect
passed
test "$attempt" != "$first_id"

begin invalid-config
before=$(count)
sha256sum "$report" >"$out/invalid-config.previous-report.sha256"
jq '.provider.type = "unsupported-provider"' "$input/cluster-a.json" >"$config"
if systemctl start "$unit"; then
  echo 'Invalid configuration unexpectedly succeeded' >&2
  exit 1
fi
collect
test "$(count)" = "$before"
jq -s -e 'any(.[]; (.MESSAGE // "") | contains("unsupported provider.type"))' "$out/$label.journal.jsonl" >/dev/null
sha256sum -c "$out/invalid-config.previous-report.sha256"
systemctl reset-failed "$unit"

begin overlap-and-stop
slow_config
before=$(count)
systemctl start --no-block "$unit"
wait_slow
pid=$(systemctl show "$unit" -p MainPID --value)
invocation=$(systemctl show "$unit" -p InvocationID --value)
test "$pid" -gt 0
test -n "$invocation"
systemctl start --no-block "$unit"
mkdir -p /run/systemd/system/pgdrill-cluster-a.timer.d
printf '[Timer]\nOnCalendar=\nOnActiveSec=1s\nRandomizedDelaySec=0\nAccuracySec=1s\n' >/run/systemd/system/pgdrill-cluster-a.timer.d/test.conf
systemctl daemon-reload
systemctl start "$timer"
for _ in $(seq 1 10); do
  [[ -n "$(systemctl show "$timer" -p LastTriggerUSec --value)" ]] && break
  sleep 1
done
systemctl show "$timer" -p LastTriggerUSec -p ActiveState >"$out/timer-trigger.txt"
test "$(systemctl show "$timer" -p LastTriggerUSec --value)" != ''
systemctl disable --now "$timer"
test "$(systemctl show "$unit" -p MainPID --value)" = "$pid"
test "$(systemctl show "$unit" -p InvocationID --value)" = "$invocation"
test "$(count)" = "$((before + 1))"
systemctl stop "$unit"
collect
aborted
systemctl reset-failed "$unit"
rm /run/systemd/system/pgdrill-cluster-a.timer.d/test.conf

begin start-timeout
mkdir -p /run/systemd/system/pgdrill-cluster-a.service.d
printf '[Service]\nTimeoutStartSec=10s\n' >/run/systemd/system/pgdrill-cluster-a.service.d/test.conf
systemctl daemon-reload
if systemctl start "$unit"; then
  echo 'Start deadline unexpectedly succeeded' >&2
  exit 1
fi
collect
test "$(systemctl show "$unit" -p Result --value)" = timeout
aborted
systemctl reset-failed "$unit"
rm /run/systemd/system/pgdrill-cluster-a.service.d/test.conf
systemctl daemon-reload

begin retry
restore_config
systemctl start "$unit"
collect
passed
engine history verify -store /var/lib/pgdrill/history >"$out/history-verify.txt"
engine history list -store /var/lib/pgdrill/history -limit 100 -format json >"$out/history.json"
test "$(count)" = 5
jq -e '(.attempts | map(.run_id) | unique | length == 5) and (.attempts | map(.attempt_id) | unique | length == 5)' "$out/history.json" >/dev/null
test "$(systemctl is-active "$timer" || true)" = inactive
printf 'inactive\n' >"$out/timer-final.txt"
(cd /srv/pgdrill-scheduling/repository && find . -type f -print0 | sort -z | xargs -0 sha256sum) >"$out/repository-after.sha256"
cmp "$out/repository-before.sha256" "$out/repository-after.sha256"
tar -C /var/lib/pgdrill -czf "$out/history.tar.gz" history
printf 'All lifecycle checks passed\n'
