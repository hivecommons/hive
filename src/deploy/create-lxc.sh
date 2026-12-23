#!/usr/bin/env bash
set -euo pipefail

# create-lxc.sh — Create a Proxmox LXC container for Hive v2 (Docker-based).
#
# Run this on the Proxmox host.
# Usage (pick one auth mode):
#   bash create-lxc.sh [--ctid 111] [--hostname hive-certus] --password <strong-password>
#   bash create-lxc.sh [--ctid 111] [--hostname hive-certus] --no-password --ssh-key /root/.ssh/id_ed25519.pub
#
# --password:    enables SSH root password auth (temporary — disable after adding a key)
# --no-password: key-only mode — no root password, SSH password auth disabled;
#                requires --ssh-key <public-key-file on the Proxmox host>
#
# Or from your Mac (sshpass -f reads the password from a 0600 file, keeping it
# out of argv, shell history and the process list):
#   sshpass -f <password-file> ssh root@<proxmox-ip> 'bash -s' < create-lxc.sh
#
# After creation, run bootstrap-lxc.sh inside the container (the next-steps
# output prints the exact command, pinned to BOOTSTRAP_REF):
#   pct exec <CTID> -- bash -c 'curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/<tag-or-sha>/src/deploy/bootstrap-lxc.sh | bash'

# Ref the bootstrap script is fetched from — an immutable release tag, never
# a mutable branch/HEAD ref: whatever the documented command pipes into a root
# shell must be a fixed, auditable revision (#26007). Bump the default when
# cutting a release; override per-run with BOOTSTRAP_REF=<tag-or-sha>.
BOOTSTRAP_REF="${BOOTSTRAP_REF:-v6.363.0}"

CTID="${CTID:-111}"
HOSTNAME="${LXC_HOSTNAME:-hive}"
PASSWORD="${LXC_PASSWORD:-}"
KEY_ONLY=0
SSH_KEY_FILE="${LXC_SSH_KEY:-}"
TEMPLATE="local:vztmpl/ubuntu-24.04-standard_24.04-2_amd64.tar.zst"
STORAGE="local-lvm"
DISK_SIZE=16
RAM_MB=4096
SWAP_MB=512
CORES=4

while [[ $# -gt 0 ]]; do
  case "$1" in
    --ctid)     CTID="$2"; shift 2 ;;
    --hostname) HOSTNAME="$2"; shift 2 ;;
    --password) PASSWORD="$2"; shift 2 ;;
    # --no-password: key-only mode — no root password, SSH password auth disabled (requires --ssh-key)
    --no-password) KEY_ONLY=1; shift ;;
    --ssh-key)  SSH_KEY_FILE="$2"; shift 2 ;;
    --disk)     DISK_SIZE="$2"; shift 2 ;;
    --memory)   RAM_MB="$2"; shift 2 ;;
    --cores)    CORES="$2"; shift 2 ;;
    *)          echo "Unknown option: $1"; exit 1 ;;
  esac
done

# Auth mode validation — no insecure defaults.
if [[ "${KEY_ONLY}" -eq 1 ]]; then
  if [[ -n "${PASSWORD}" ]]; then
    echo "ERROR: --no-password and --password are mutually exclusive."
    exit 1
  fi
  if [[ -z "${SSH_KEY_FILE}" ]]; then
    echo "ERROR: --no-password requires --ssh-key <public-key-file> so root stays reachable over SSH."
    exit 1
  fi
  if [[ ! -f "${SSH_KEY_FILE}" ]]; then
    echo "ERROR: SSH public key file not found: ${SSH_KEY_FILE}"
    exit 1
  fi
elif [[ -z "${PASSWORD}" ]]; then
  echo "ERROR: --password <password> is required (no default to prevent accidental weak credentials)."
  echo "  Supply a strong password: --password \$(openssl rand -hex 16)"
  echo "  Or provision key-only: --no-password --ssh-key <public-key-file>"
  exit 1
fi

# Check if template exists, download if not
if ! pveam list local | grep -q "ubuntu-24.04-standard"; then
  echo "=== Downloading Ubuntu 24.04 template ==="
  pveam update
  pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst
fi

# Check if CTID is in use
if pct status "${CTID}" &>/dev/null; then
  echo "ERROR: CTID ${CTID} already exists. Pick a different ID or destroy first."
  exit 1
fi

# Key-only mode injects the public key; password mode sets the root password.
AUTH_ARGS=()
if [[ "${KEY_ONLY}" -eq 1 ]]; then
  AUTH_ARGS+=(--ssh-public-keys "${SSH_KEY_FILE}")
else
  AUTH_ARGS+=(--password "${PASSWORD}")
  if [[ -n "${SSH_KEY_FILE}" ]]; then
    AUTH_ARGS+=(--ssh-public-keys "${SSH_KEY_FILE}")
  fi
fi

echo "=== Creating LXC ${CTID} (${HOSTNAME}) ==="
pct create "${CTID}" "${TEMPLATE}" \
  --hostname "${HOSTNAME}" \
  --storage "${STORAGE}" \
  --rootfs "${STORAGE}:${DISK_SIZE}" \
  --memory "${RAM_MB}" \
  --swap "${SWAP_MB}" \
  --cores "${CORES}" \
  --net0 "name=eth0,bridge=vmbr0,ip=dhcp" \
  --features "nesting=1,keyctl=1" \
  --unprivileged 0 \
  --start 0 \
  "${AUTH_ARGS[@]}"

# Docker-in-LXC requires AppArmor unconfined + no cap drop
echo "=== Configuring LXC for Docker compatibility ==="
cat >> "/etc/pve/lxc/${CTID}.conf" <<'EOF'
lxc.apparmor.profile: unconfined
lxc.cap.drop:
EOF

echo "=== Starting LXC ==="
pct start "${CTID}"
sleep 5

if [[ "${KEY_ONLY}" -eq 1 ]]; then
  echo "=== Hardening SSH (key-based auth only) ==="
  pct exec "${CTID}" -- bash -c '
    sed -i "s/^#*PermitRootLogin.*/PermitRootLogin prohibit-password/" /etc/ssh/sshd_config
    sed -i "s/^#*PasswordAuthentication.*/PasswordAuthentication no/" /etc/ssh/sshd_config
    systemctl restart sshd
  '
else
  echo "=== Enabling SSH with root password auth (temporary — disable after adding SSH key) ==="
  pct exec "${CTID}" -- bash -c '
    sed -i "s/^#*PermitRootLogin.*/PermitRootLogin yes/" /etc/ssh/sshd_config
    sed -i "s/^#*PasswordAuthentication.*/PasswordAuthentication yes/" /etc/ssh/sshd_config
    systemctl restart sshd
  '
fi

echo "=== LXC IP address ==="
LXC_IP=$(pct exec "${CTID}" -- ip -4 addr show eth0 | grep -oP '(?<=inet )\d+\.\d+\.\d+\.\d+' || echo "unknown")
echo "  IP: ${LXC_IP}"

echo ""
echo "=== LXC ${CTID} (${HOSTNAME}) created ==="
echo ""
if [[ "${KEY_ONLY}" -eq 1 ]]; then
  echo "SSH:  ssh root@${LXC_IP}  (key-based auth only — password auth disabled)"
else
  # Never echo the password itself: terminal scrollback, session capture and
  # shell history all outlive the bootstrap (#26048).
  echo "SSH:  ssh root@${LXC_IP}  (password: the one passed via --password / \$LXC_PASSWORD — not echoed here)"
  echo ""
  echo "⚠️  SECURITY: SSH root password auth is enabled for initial bootstrap only."
  echo "   Prefer provisioning key-only from the start: --no-password --ssh-key <public-key-file>."
  echo "   After installing your SSH public key, disable password auth:"
  echo "   pct exec ${CTID} -- bash -c 'sed -i s/PasswordAuthentication yes/PasswordAuthentication no/ /etc/ssh/sshd_config && systemctl restart sshd'"
fi
echo ""
echo "Next: run the bootstrap script inside the LXC."
echo "  Fetched at immutable ref ${BOOTSTRAP_REF} (not a moving branch ref) so the"
echo "  revision that runs as root is auditable; set BOOTSTRAP_REF=<tag-or-sha> to change it."
echo "  pct exec ${CTID} -- bash -c 'apt-get update -qq && apt-get install -y -qq curl && curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/${BOOTSTRAP_REF}/src/deploy/bootstrap-lxc.sh | bash'"
echo ""
echo "Or via SSH:"
if [[ "${KEY_ONLY}" -eq 1 ]]; then
  echo "  ssh root@${LXC_IP} 'apt-get update -qq && apt-get install -y -qq curl && curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/${BOOTSTRAP_REF}/src/deploy/bootstrap-lxc.sh | bash'"
else
  # Passing the password as an sshpass command-line argument would put it in
  # the Proxmox host's shell history and in the process list (ps) for the
  # length of the call. The suggested lines below instead read it at a hidden
  # read -rs prompt into a 0600 file under umask 077 (all inside a subshell,
  # so the operator's own shell keeps its umask), invoke sshpass -f, and
  # remove the file afterwards — the value is never typed on a command line
  # (#26048).
  # shellcheck disable=SC2028 # the \\n is a literal for the operator to paste, not an escape echo should expand
  echo "  (umask 077 && IFS= read -rsp 'root password: ' PW && printf '%s\\n' \"\$PW\" > /root/.hive-ct-${CTID}.pass); echo"
  echo "  sshpass -f /root/.hive-ct-${CTID}.pass ssh root@${LXC_IP} 'apt-get update -qq && apt-get install -y -qq curl && curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/${BOOTSTRAP_REF}/src/deploy/bootstrap-lxc.sh | bash'; rm -f /root/.hive-ct-${CTID}.pass"
fi
