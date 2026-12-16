#!/bin/bash
# OKE node cloud-init for the CI pool. Grow the root filesystem to the full
# boot volume BEFORE the kubelet starts (the image ships a ~30 GB root, which
# fits one runner pod's ephemeral-storage request, not eight; a kubelet that
# starts first keeps advertising the small size), then join the cluster.
/usr/libexec/oci-growfs -y
curl --fail -H "Authorization: Bearer Oracle" -L0 http://169.254.169.254/opc/v2/instance/metadata/oke_init_script | base64 --decode >/var/run/oke-init.sh
bash /var/run/oke-init.sh
