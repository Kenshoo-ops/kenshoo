#!/usr/bin/env bash
# Asserts the chart's guarantees against the rendered manifests. Needs helm and yq (mikefarah).
set -uo pipefail
cd "$(dirname "$0")"
failures=0
render() { helm template kenshoo . -f ci/example-values.yaml "$@" 2>&1; }
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; shift; for l in "$@"; do echo "     $l"; done; failures=$((failures + 1)); }

# eq NAME KIND YQ_EXPR WANT [helm args]: the rendered object of this kind has WANT at YQ_EXPR
eq() {
  local name=$1 kind=$2 expr=$3 want=$4 out got; shift 4
  out=$(render "$@") || { fail "$name" "helm template failed: $out"; return; }
  got=$(printf '%s\n' "$out" | yq "select(.kind == \"$kind\") | $expr" 2>&1)
  if [[ "$got" = "$want" ]]; then pass "$name"; else fail "$name" "got:  $got" "want: $want"; fi
}
# eq_cfg NAME YQ_EXPR WANT [helm args]: the same for the YAML file inside the ConfigMap
eq_cfg() {
  local name=$1 expr=$2 want=$3 out got; shift 3
  out=$(render "$@") || { fail "$name" "helm template failed: $out"; return; }
  got=$(printf '%s\n' "$out" | yq 'select(.kind == "ConfigMap") | .data["kenshoo.yaml"]' | yq "$expr" 2>&1)
  if [[ "$got" = "$want" ]]; then pass "$name"; else fail "$name" "got:  $got" "want: $want"; fi
}
# refuses NAME MESSAGE [helm args]: rendering must fail, and the error must contain MESSAGE
refuses() {
  local name=$1 want=$2 out; shift 2
  if out=$(render "$@"); then fail "$name" "rendering succeeded, want an error containing: $want"; return; fi
  case "$out" in *"$want"*) pass "$name" ;; *) fail "$name" "error was: $out" ;; esac
}

P='.spec.jobTemplate.spec.template.spec'
eq "a running job is never overlapped" CronJob '.spec.concurrencyPolicy' Forbid
eq "a bad backup is not retried" CronJob '.spec.jobTemplate.spec.backoffLimit' 0
eq "the run has a hard deadline" CronJob '.spec.jobTemplate.spec.activeDeadlineSeconds' 1800
eq "postgres is a native sidecar" CronJob "$P"'.initContainers[0].restartPolicy' Always
eq "readiness is checked over TCP" CronJob "$P"'.initContainers[0].startupProbe.exec.command | join(" ")' "pg_isready -h 127.0.0.1 -U postgres"
eq "postgres listens on loopback only" CronJob "$P"'.initContainers[0].args | join(" ")' "-c listen_addresses=127.0.0.1"
eq "the admin DSN is the pod's loopback" CronJob "$P"'.containers[0].env[] | select(.name == "KENSHOO_ADMIN_DSN") | .value' "postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable"
eq "the service account token is not mounted" CronJob "$P"'.automountServiceAccountToken' false
eq "the pod runs as non-root" CronJob "$P"'.securityContext.runAsNonRoot' true
eq "kenshoo has a read-only root filesystem" CronJob "$P"'.containers[0].securityContext.readOnlyRootFilesystem' true
eq "no credentials without a Secret" CronJob "$P"'.containers[0].env | length' 1
eq "credentials come from the named Secret" CronJob "$P"'.containers[0].env[] | select(.name == "AWS_ACCESS_KEY_ID") | .valueFrom.secretKeyRef.name' s3-creds --set credentialsSecret=s3-creds

img=$(render | yq 'select(.kind == "CronJob") | '"$P"'.containers[0].image')
if [[ $img =~ ^ghcr\.io/kenshoo-ops/kenshoo@sha256:[0-9a-f]{64}$ ]]; then pass "the image is pinned by digest"; else fail "the image is pinned by digest" "got: $img"; fi

eq "the pod is isolated for ingress and egress" NetworkPolicy '.spec.policyTypes | join(",")' "Ingress,Egress"
eq "nothing may connect in" NetworkPolicy '.spec.ingress | length' 0
eq "only DNS and the object store may be reached" NetworkPolicy '.spec.egress | length' 2
eq "DNS is allowed to CoreDNS only" NetworkPolicy '.spec.egress[0].to[0].podSelector.matchLabels["k8s-app"]' kube-dns
eq "DNS works over UDP and TCP" NetworkPolicy '.spec.egress[0].ports | map(.protocol) | join(",")' "UDP,TCP"
eq "the object store peer comes from the values" NetworkPolicy '.spec.egress[1].to[0].ipBlock.cidr' 203.0.113.0/24
eq "the object store port comes from the values" NetworkPolicy '.spec.egress[1].ports[0].port' 443
eq "the policy can be switched off" NetworkPolicy '.kind' "" --set networkPolicy.enabled=false --set-json 'networkPolicy.objectStore.to=[]'
refuses "an enabled policy without an object store is refused" "networkPolicy.objectStore.to is required" --set-json 'networkPolicy.objectStore.to=[]'
refuses "an enabled policy without a port is refused" "networkPolicy.objectStore.ports is required" --set-json 'networkPolicy.objectStore.ports=[]'

# The policy must select the job's pods: if the labels ever drift apart, it selects nothing
# and the job runs unprotected without any error.
policy_selects_the_pods() {
  local name="the policy selects the job's pods" out sel pod pair
  out=$(render) || { fail "$name" "helm template failed: $out"; return; }
  sel=$(printf '%s\n' "$out" | yq 'select(.kind == "NetworkPolicy") | .spec.podSelector.matchLabels | to_entries | .[] | .key + "=" + .value')
  pod=$(printf '%s\n' "$out" | yq "select(.kind == \"CronJob\") | .spec.jobTemplate.spec.template.metadata.labels | to_entries | .[] | .key + \"=\" + .value")
  [[ -n "$sel" ]] || { fail "$name" "the policy selects nothing"; return; }
  while IFS= read -r pair; do
    printf '%s\n' "$pod" | grep -qxF "$pair" || { fail "$name" "the pod template lacks the label $pair"; return; }
  done <<< "$sel"
  pass "$name"
}
policy_selects_the_pods

eq_cfg "target.version defaults to postgres.major" '.target.version' 16
eq_cfg "target.version follows postgres.major" '.target.version' 15 --set postgres.major=15
eq_cfg "the user cannot override the generated target" '.target.version' 16 --set config.target.version=99
eq_cfg "the checks come from the values" '.checks[0].name' users-not-empty

refuses "a missing bucket is refused" "bucket is required" --set config.source.storage.bucket=
refuses "a missing region is refused" "region is required" --set config.source.storage.region=
refuses "no checks is refused" "at least one check" --set-json 'config.checks=[]'
refuses "a tag instead of a digest is refused" "must look like sha256" --set image.digest=latest
refuses "an empty digest is refused" "image.digest is required" --set image.digest=
refuses "a deadline too short for the restore timeout is refused" "must be at least" --set config.limits.restore_timeout=45m
refuses "a deadline one minute short of the margin is refused" "must be at least" --set config.limits.restore_timeout=26m
eq "a deadline exactly at the margin is accepted" CronJob '.spec.jobTemplate.spec.activeDeadlineSeconds' 1800 --set config.limits.restore_timeout=25m
eq "an unset restore timeout uses the 15m default" CronJob '.spec.jobTemplate.spec.activeDeadlineSeconds' 1800 --set config.limits.restore_timeout=null
refuses "a restore timeout that is not a duration is refused" "invalid duration" --set config.limits.restore_timeout=forever
refuses "a negative restore timeout is refused" "must not be negative" --set config.limits.restore_timeout=-5m
refuses "a negative timeout under one second is still negative" "must not be negative" --set config.limits.restore_timeout=-500ms
eq "a timeout under one second is not the 15m default" CronJob '.spec.jobTemplate.spec.activeDeadlineSeconds' 301 --set config.limits.restore_timeout=500ms --set job.activeDeadlineSeconds=301
refuses "a timeout under one second still counts as one second" "must be at least" --set config.limits.restore_timeout=500ms --set job.activeDeadlineSeconds=300
refuses "a fractional timeout is rounded up, not down" "must be at least" --set config.limits.restore_timeout=1500ms --set job.activeDeadlineSeconds=301
refuses "a zero restore timeout means the 15m default, so a deadline one second short is refused" "must be at least" --set config.limits.restore_timeout=0 --set job.activeDeadlineSeconds=1199
refuses "0s is the same as 0" "must be at least" --set config.limits.restore_timeout=0s --set job.activeDeadlineSeconds=1199
eq "a zero restore timeout with a deadline exactly at the 15m margin is accepted" CronJob '.spec.jobTemplate.spec.activeDeadlineSeconds' 1200 --set config.limits.restore_timeout=0 --set job.activeDeadlineSeconds=1200

# The results store: its own bucket, its own Secret, its own egress rule.
R="ci/results-values.yaml"
eq_cfg "the results block reaches the config" '.results.storage.bucket' kenshoo-results -f "$R"
eq "the results key comes from the results Secret" CronJob "$P"'.containers[0].env[] | select(.name == "KENSHOO_RESULTS_ACCESS_KEY_ID") | .valueFrom.secretKeyRef.name' results-creds -f "$R"
eq "the results key uses its own Secret key" CronJob "$P"'.containers[0].env[] | select(.name == "KENSHOO_RESULTS_ACCESS_KEY_ID") | .valueFrom.secretKeyRef.key' KENSHOO_RESULTS_ACCESS_KEY_ID -f "$R"
eq "the results secret comes from the results Secret" CronJob "$P"'.containers[0].env[] | select(.name == "KENSHOO_RESULTS_SECRET_ACCESS_KEY") | .valueFrom.secretKeyRef.name' results-creds -f "$R"
eq "the results secret uses its own Secret key" CronJob "$P"'.containers[0].env[] | select(.name == "KENSHOO_RESULTS_SECRET_ACCESS_KEY") | .valueFrom.secretKeyRef.key' KENSHOO_RESULTS_SECRET_ACCESS_KEY -f "$R"
eq "the backup credentials still come from their own Secret" CronJob "$P"'.containers[0].env[] | select(.name == "AWS_ACCESS_KEY_ID") | .valueFrom.secretKeyRef.name' s3-creds -f "$R"
eq "results add one egress rule" NetworkPolicy '.spec.egress | length' 3 -f "$R"
eq "the object store rule is unchanged by results" NetworkPolicy '.spec.egress[1].to[0].ipBlock.cidr' 203.0.113.0/24 -f "$R"
eq "the results store peer comes from the values" NetworkPolicy '.spec.egress[2].to[0].ipBlock.cidr' 198.51.100.0/24 -f "$R"
eq "the results store port comes from the values" NetworkPolicy '.spec.egress[2].ports[0].port' 8443 -f "$R"
eq "with the policy off, results need no egress rule" NetworkPolicy '.kind' "" -f "$R" --set networkPolicy.enabled=false --set-json 'networkPolicy.resultsStore={}'
refuses "results without credentials are refused" "config.results needs resultsCredentialsSecret" -f "$R" --set resultsCredentialsSecret=
refuses "credentials without results are refused" "resultsCredentialsSecret is set but config.results is not" --set resultsCredentialsSecret=results-creds
refuses "results may not share the backups' Secret" "must not be the same Secret" -f "$R" --set resultsCredentialsSecret=s3-creds
refuses "results without a store peer are refused" "networkPolicy.resultsStore.to is required" -f "$R" --set-json 'networkPolicy.resultsStore.to=[]'
refuses "results without a store port are refused" "networkPolicy.resultsStore.ports is required" -f "$R" --set-json 'networkPolicy.resultsStore.ports=[]'

echo
if [[ "$failures" -ne 0 ]]; then echo "$failures check(s) failed"; exit 1; fi
echo "all checks passed"
