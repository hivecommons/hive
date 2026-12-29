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

# k8s_iso_valid_url URL - a http(s) base URL with no credentials, query or
# fragment: the shape the brokered generators accept for an upstream base.
k8s_iso_valid_url() {
  local shape='^https?://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$'
  [[ "$1" =~ $shape ]]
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

# The only host-name policy this file can generate. A standard NetworkPolicy
# cannot match a host name; a CiliumNetworkPolicy with toFQDNs can, on a
# cluster whose network plugin is Cilium. Opt-in: HIVE_K8S_EGRESS_FQDN_POLICY.
K8S_ISO_FQDN_POLICY="cilium"

# k8s_iso_url_host URL - the host of a http(s)/ws(s) URL, or nothing when the
# URL is empty or has no scheme this file understands. The value still has to
# pass k8s_iso_valid_host before it lands in YAML.
k8s_iso_url_host() {
  local url="$1" scheme rest host
  [[ "$url" == *"://"* ]] || return 0
  scheme="${url%%://*}"
  case "$scheme" in http|https|ws|wss) ;; *) return 0 ;; esac
  rest="${url#*://}"
  host="${rest%%/*}"
  host="${host%%\?*}"
  host="${host##*@}"
  host="${host%%:*}"
  [[ -n "$host" ]] && printf '%s\n' "$host"
  return 0
}

# k8s_iso_url_hosts URL,URL - the hosts of a comma-separated list of URLs
# (HIVE_HUB may name more than one hub; see bin/contributor-relay.js), one
# per line, so a caller can build a host list without an unquoted expansion.
# Empty entries are skipped. An entry that is not an http(s)/ws(s) URL this
# file can read a host from is refused on stderr with status 1: a caller
# that names every hub's host must not drop one silently (a hub whose host
# is not named is a hub the pod cannot reach). Each value still has to pass
# k8s_iso_valid_host before it lands in YAML.
k8s_iso_url_hosts() {
  local rest="$1" url host out=""
  while [[ -n "$rest" ]]; do
    url="${rest%%,*}"
    if [[ "$rest" == *,* ]]; then rest="${rest#*,}"; else rest=""; fi
    # Trim leading and trailing spaces only (the relay trims its hub list
    # the same way); a space inside a URL is left for the caller's
    # k8s_iso_valid_host check to refuse.
    url="${url#"${url%%[![:space:]]*}"}"
    url="${url%"${url##*[![:space:]]}"}"
    [[ -n "$url" ]] || continue
    host="$(k8s_iso_url_host "$url")"
    if [[ -z "$host" ]]; then
      echo "k8s_iso_url_hosts: cannot read a host from '${url}': not an http(s)/ws(s) URL" >&2
      return 1
    fi
    out+="${host}"$'\n'
  done
  # Emitted only once every entry has been read: a refusing call must not
  # leave a partial host list on stdout for a caller that ignores status.
  [[ -n "$out" ]] && printf '%s' "$out"
  return 0
}

# k8s_iso_print_list "a,b,c" - one entry per line, so a caller can loop over
# or pipe a comma-joined list without an unquoted expansion, whose glob
# characters would undergo pathname expansion.
k8s_iso_print_list() {
  local rest="$1" entry
  while [[ -n "$rest" ]]; do
    entry="${rest%%,*}"
    if [[ "$rest" == *,* ]]; then rest="${rest#*,}"; else rest=""; fi
    [[ -n "$entry" ]] || continue
    printf '%s\n' "$entry"
  done
  return 0
}

# k8s_iso_valid_host HOST - a host an FQDN rule can name: a dotted DNS name,
# not an address literal, not an in-cluster service (a `.svc` name resolves
# inside the cluster; use HIVE_K8S_EGRESS_CIDRS for those destinations).
k8s_iso_valid_host() {
  local host="$1"
  [[ "$host" =~ ^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$ ]] || return 1
  [[ "$host" =~ ^[0-9.]+$ ]] && return 1
  [[ "$host" == *.svc || "$host" == *.svc.* ]] && return 1
  return 0
}

# k8s_iso_cilium_policy IND NS NAME NAME_VAL COMPONENT_VAL DNS_NS "HOSTS" "PORTS"
# - a CiliumNetworkPolicy whose egress allows cluster DNS (through Cilium's
# DNS proxy) and the listed HOSTS (comma-separated) on the listed PORTS
# (comma-separated). Generated NEXT TO the standard NetworkPolicy, which must
# then carry no address-level external rule of its own: Cilium allows traffic
# either policy allows, so a public-addresses fallback would make the
# host-name policy decorative. Off unless the operator asked for it, and only
# enforceable where Cilium is the network plugin — everywhere else egress
# fails closed rather than open.
k8s_iso_cilium_policy() {
  local ind="$1" ns="$2" name="$3" name_val="$4" component_val="$5" dns_ns="$6" hosts="$7" ports="$8"
  local entry port IFS
  printf '%s---\n' "$ind"
  printf '%s# Host-name egress policy (HIVE_K8S_EGRESS_FQDN_POLICY=%s): a\n' "$ind" "$K8S_ISO_FQDN_POLICY"
  printf '%s# CiliumNetworkPolicy, enforceable only where Cilium is the network plugin.\n' "$ind"
  printf '%s# The standard NetworkPolicy above keeps DNS and drops its address rule, so\n' "$ind"
  printf '%s# these names are the only external destinations. The name list in the DNS\n' "$ind"
  printf '%s# rule below is not a limit on DNS lookups: the standard policy also allows\n' "$ind"
  printf '%s# DNS, with no name rule, and Cilium allows what either policy allows.\n' "$ind"
  printf '%sapiVersion: cilium.io/v2\n' "$ind"
  printf '%skind: CiliumNetworkPolicy\n' "$ind"
  printf '%smetadata:\n' "$ind"
  printf '%s  name: %s\n' "$ind" "$name"
  printf '%s  namespace: %s\n' "$ind" "$ns"
  printf '%s  labels:\n' "$ind"
  printf '%s    app.kubernetes.io/name: %s\n' "$ind" "$name_val"
  printf '%s    app.kubernetes.io/component: %s\n' "$ind" "$component_val"
  printf '%sspec:\n' "$ind"
  printf '%s  endpointSelector:\n' "$ind"
  printf '%s    matchLabels:\n' "$ind"
  printf '%s      app.kubernetes.io/name: %s\n' "$ind" "$name_val"
  printf '%s      app.kubernetes.io/component: %s\n' "$ind" "$component_val"
  printf '%s  egress:\n' "$ind"
  printf '%s    # Cluster DNS through the Cilium DNS proxy, so toFQDNs can learn the\n' "$ind"
  printf '%s    # addresses of the names below. The selector assumes the conventional\n' "$ind"
  printf '%s    # k8s-app=kube-dns label on the DNS pods.\n' "$ind"
  printf '%s    - toEndpoints:\n' "$ind"
  printf '%s        - matchLabels:\n' "$ind"
  printf '%s            "k8s:io.kubernetes.pod.namespace": %s\n' "$ind" "$dns_ns"
  printf '%s            "k8s:k8s-app": kube-dns\n' "$ind"
  printf '%s      toPorts:\n' "$ind"
  printf '%s        - ports:\n' "$ind"
  printf '%s            - port: "53"\n' "$ind"
  printf '%s              protocol: ANY\n' "$ind"
  printf '%s          rules:\n' "$ind"
  printf '%s            dns:\n' "$ind"
  IFS=','
  for entry in $hosts; do
    [[ -n "$entry" ]] || continue
    printf '%s              - matchPattern: "%s"\n' "$ind" "$entry"
  done
  printf '%s    - toFQDNs:\n' "$ind"
  for entry in $hosts; do
    [[ -n "$entry" ]] || continue
    printf '%s        - matchName: "%s"\n' "$ind" "$entry"
  done
  printf '%s      toPorts:\n' "$ind"
  printf '%s        - ports:\n' "$ind"
  for port in $ports; do
    [[ -n "$port" ]] || continue
    printf '%s            - port: "%s"\n' "$ind" "$port"
    printf '%s              protocol: TCP\n' "$ind"
  done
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

# k8s_iso_pod_security IND [SERVICE_ACCOUNT] - pod-level settings: no
# service-account token, no service environment variables, non-root, the
# runtime's default seccomp. SERVICE_ACCOUNT (HIVE_K8S_SERVICE_ACCOUNT) names
# an existing account for clusters that admit the fixed uid by account, such
# as OpenShift; its token is still not mounted.
k8s_iso_pod_security() {
  local ind="$1" service_account="${2:-}"
  if [[ -n "$service_account" ]]; then
    printf '%sserviceAccountName: %s\n' "$ind" "$service_account"
  fi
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
