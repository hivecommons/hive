# shellcheck shell=bash
# k8s-isolation.sh - the YAML fragments of the opt-in ClankeR isolation
# option, shared by `just contribute-k8s` (HIVE_K8S_ISOLATION=hardened) and
# bin/clanker-brokered-k8s.sh so the two cannot drift apart.
#
# Every function PRINTS YAML at the indent it is given and reads nothing but
# its arguments and the knobs named here. Nothing in this file is used unless
# an operator turned the option on. Design: src/docs/clanker-isolation.md.
#
# Portable to bash 3.2 (macOS) and sourced under `set -u`.

# The contributor image's unprivileged user (src/Dockerfile.contributor:
# `useradd -u 1000 dev`) and its home.
K8S_ISO_UID=1000
K8S_ISO_HOME="/home/dev"
# Writable paths the worker needs once the root filesystem is read-only.
K8S_ISO_WRITABLE_PATHS="$K8S_ISO_HOME /tmp /var/run/hive-metrics"
# Addresses a worker has no business reaching: other pods and services, the
# node network, and the cloud metadata endpoint (169.254.169.254).
K8S_ISO_PRIVATE_V4="10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10"
K8S_ISO_PRIVATE_V6="fc00::/7 fe80::/10"
# Cluster DNS: 53 on most clusters, 5353 where the DNS pods listen there.
K8S_ISO_DNS_PORTS="53 5353"
# shellcheck disable=SC2034 # consumed by the generators that source this library (Justfile, bin/clanker-brokered-k8s.sh, bin/clanker-relay-brokered-k8s.sh), not by this file
K8S_ISO_DEFAULT_DNS_NAMESPACE="kube-system"
K8S_ISO_HTTPS_PORT=443
K8S_ISO_HTTP_PORT=80
K8S_ISO_MAX_NAME_LEN=253

# k8s_iso_valid_name NAME - a DNS-1123 subdomain (RuntimeClass, namespace).
k8s_iso_valid_name() {
  local name="$1"
  (( ${#name} >= 1 && ${#name} <= K8S_ISO_MAX_NAME_LEN )) || return 1
  [[ "$name" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$ ]]
}

# k8s_iso_valid_cidrs "a,b,c" - every entry is an IPv4 or IPv6 CIDR. The
# values land in YAML, so anything else is refused rather than quoted.
k8s_iso_valid_cidrs() {
  local list="$1" entry
  local IFS=','
  for entry in $list; do
    entry="${entry// /}"
    [[ -n "$entry" ]] || continue
    if [[ "$entry" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/([0-9]|[12][0-9]|3[0-2])$ ]]; then continue; fi
    if [[ "$entry" == *:* && "$entry" =~ ^[0-9A-Fa-f:]+/([0-9]|[1-9][0-9]|1[01][0-9]|12[0-8])$ ]]; then continue; fi
    return 1
  done
  return 0
}

# k8s_iso_url_port URL - the TCP port a URL connects to, or nothing when the
# URL is empty or has no scheme this file understands.
k8s_iso_url_port() {
  local url="$1" scheme rest hostport port
  [[ "$url" == *"://"* ]] || return 0
  scheme="${url%%://*}"
  rest="${url#*://}"
  hostport="${rest%%/*}"
  hostport="${hostport##*@}"
  port=""
  if [[ "$hostport" =~ :([0-9]+)$ ]]; then
    port="${BASH_REMATCH[1]}"
  else
    case "$scheme" in
      https|wss) port="$K8S_ISO_HTTPS_PORT" ;;
      http|ws) port="$K8S_ISO_HTTP_PORT" ;;
    esac
  fi
  [[ -n "$port" ]] && printf '%s\n' "$port"
  return 0
}

# k8s_iso_ports URL... - the distinct ports of the given URLs plus 443
# (GitHub), one per line.
k8s_iso_ports() {
  local url
  {
    printf '%s\n' "$K8S_ISO_HTTPS_PORT"
    for url in "$@"; do k8s_iso_url_port "$url"; done
  } | sort -n -u
}

# k8s_iso_pod_security IND - pod-level settings: no service-account token,
# no service environment variables, non-root, the runtime's default seccomp.
k8s_iso_pod_security() {
  local ind="$1"
  printf '%sautomountServiceAccountToken: false\n' "$ind"
  printf '%senableServiceLinks: false\n' "$ind"
  printf '%ssecurityContext:\n' "$ind"
  printf '%s  runAsNonRoot: true\n' "$ind"
  printf '%s  runAsUser: %s\n' "$ind" "$K8S_ISO_UID"
  printf '%s  runAsGroup: %s\n' "$ind" "$K8S_ISO_UID"
  printf '%s  fsGroup: %s\n' "$ind" "$K8S_ISO_UID"
  printf '%s  seccompProfile:\n' "$ind"
  printf '%s    type: RuntimeDefault\n' "$ind"
}

# k8s_iso_container_security IND READONLY - container-level settings.
# READONLY is 1 for a read-only root filesystem.
k8s_iso_container_security() {
  local ind="$1" readonly_root="$2"
  printf '%ssecurityContext:\n' "$ind"
  printf '%s  allowPrivilegeEscalation: false\n' "$ind"
  printf '%s  privileged: false\n' "$ind"
  if [[ "$readonly_root" == "1" ]]; then
    printf '%s  readOnlyRootFilesystem: true\n' "$ind"
  fi
  printf '%s  capabilities:\n' "$ind"
  printf '%s    drop:\n' "$ind"
  printf '%s      - ALL\n' "$ind"
}

# k8s_iso_volume_name PATH - a stable volume name for a writable path.
k8s_iso_volume_name() {
  local name="${1#/}"
  name="${name//\//-}"
  printf 'scratch-%s' "$name"
}

# k8s_iso_volume_mounts IND - mounts for the writable paths.
k8s_iso_volume_mounts() {
  local ind="$1" path
  printf '%svolumeMounts:\n' "$ind"
  for path in $K8S_ISO_WRITABLE_PATHS; do
    printf '%s  - name: %s\n' "$ind" "$(k8s_iso_volume_name "$path")"
    printf '%s    mountPath: %s\n' "$ind" "$path"
  done
}

# k8s_iso_volume_items IND - the emptyDir volumes behind those mounts, as
# list items (the caller prints the `volumes:` key).
k8s_iso_volume_items() {
  local ind="$1" path
  for path in $K8S_ISO_WRITABLE_PATHS; do
    printf '%s- name: %s\n' "$ind" "$(k8s_iso_volume_name "$path")"
    printf '%s  emptyDir: {}\n' "$ind"
  done
}

# k8s_iso_dns_rule IND NAMESPACE - an egress rule for cluster DNS only.
k8s_iso_dns_rule() {
  local ind="$1" ns="$2" port proto
  printf '%s- to:\n' "$ind"
  printf '%s    - namespaceSelector:\n' "$ind"
  printf '%s        matchLabels:\n' "$ind"
  printf '%s          kubernetes.io/metadata.name: %s\n' "$ind" "$ns"
  printf '%s  ports:\n' "$ind"
  for port in $K8S_ISO_DNS_PORTS; do
    for proto in UDP TCP; do
      printf '%s    - protocol: %s\n' "$ind" "$proto"
      printf '%s      port: %s\n' "$ind" "$port"
    done
  done
}

# k8s_iso_external_rule IND "CIDRS" PORT... - an egress rule for the hosts
# outside the cluster. With CIDRS (comma-separated) it allows exactly those
# blocks. Without, it allows public addresses only: a NetworkPolicy cannot
# match a host name, so the fallback keeps the worker off every in-cluster,
# node-network and metadata address rather than pretending to know GitHub's.
k8s_iso_external_rule() {
  local ind="$1" cidrs="$2" entry port
  shift 2
  printf '%s- to:\n' "$ind"
  if [[ -n "${cidrs// /}" ]]; then
    local IFS=','
    for entry in $cidrs; do
      entry="${entry// /}"
      [[ -n "$entry" ]] || continue
      printf '%s    - ipBlock:\n' "$ind"
      printf '%s        cidr: "%s"\n' "$ind" "$entry"
    done
    unset IFS
  else
    printf '%s    - ipBlock:\n' "$ind"
    printf '%s        cidr: 0.0.0.0/0\n' "$ind"
    printf '%s        except:\n' "$ind"
    for entry in $K8S_ISO_PRIVATE_V4; do printf '%s          - %s\n' "$ind" "$entry"; done
    printf '%s    - ipBlock:\n' "$ind"
    printf '%s        cidr: "::/0"\n' "$ind"
    printf '%s        except:\n' "$ind"
    for entry in $K8S_ISO_PRIVATE_V6; do printf '%s          - "%s"\n' "$ind" "$entry"; done
  fi
  printf '%s  ports:\n' "$ind"
  for port in "$@"; do
    printf '%s    - protocol: TCP\n' "$ind"
    printf '%s      port: %s\n' "$ind" "$port"
  done
}
