# acme-dns: delegated RFC 2136 zone for the hub and LKE wildcard DNS-01

The hub certificate `hive-hub/hive-wildcard-tls` covers `hive.hivecommons.dev`,
`*.hive.hivecommons.dev`, `*.lke.hive.hivecommons.dev` and
`dibs.hivecommons.dev`. The hub ingress and the mail receiver's STARTTLS both
serve it. It is issued by Let's Encrypt through DNS-01, which used to write
challenges into the hivecommons.dev zone at Cloudflare. That zone no longer
lives at Cloudflare (it moves from DNSimple to a Netlify zone the maintainers
manage), so the renewal due around 2027-01-08 fails on the old path
(hivecommons/hive#18524).

Instead of handing cert-manager a token for the whole hivecommons.dev zone, the
zone delegates one small subzone, `acme.hive.hivecommons.dev`, to a Knot DNS
server on the hub cluster. Each `_acme-challenge` name is a fixed CNAME into
that subzone, and cert-manager writes the TXT records there with TSIG-signed
RFC 2136 dynamic updates (`cnameStrategy: Follow`). The parent zone gets five
records once and never changes again.

| What                     | Value                                              |
|--------------------------|----------------------------------------------------|
| Cluster                  | OKE `hive-hub`, kubectl context `hive-oke` (ARM A1.Flex nodes) |
| Namespace                | `acme-dns`                                         |
| Server                   | Knot DNS 3.5.10, multi-arch index digest, authoritative only |
| Public IP                | `129.80.107.104` (OCI reserved public IP `hive-acme-dns`) on an OCI network load balancer, 53/udp and 53/tcp |
| Zone                     | `acme.hive.hivecommons.dev`, SOA and NS `ns-acme.hive.hivecommons.dev`, negative TTL 30s |
| Updates                  | TXT only, one TSIG key (hmac-sha256) per cluster: `acme-dns-tsig` (hub) on `hive`, `lke-hive`, `dibs`; `acme-dns-tsig-lke` (LKE) on `lke-hive` |
| ClusterIssuers           | `letsencrypt-rfc2136` and `letsencrypt-rfc2136-staging` |

## Files

| File | Applied by | What |
|------|------------|------|
| `kustomization.yaml` | `kubectl apply -k .` | namespace, Knot ConfigMap, Deployment, Service, NetworkPolicy |
| `cert-manager/clusterissuer-letsencrypt-rfc2136-staging.yaml` | step 5 | staging issuer |
| `cert-manager/clusterissuer-letsencrypt-rfc2136.yaml` | step 7 | production issuer |
| `test/certificate-staging.yaml` | step 6 | throwaway staging certificate |
| `tsig-bootstrap.yaml` | step 1, then deleted | one-shot Job that generates the TSIG key |
| `lke/` | section "LKE cluster" | the LKE cluster's own key, issuers and staging certificate |
| `secret.example.yaml` | never | shape of the two TSIG Secrets |

`src/pkg/config/acme_dns_manifests_test.go` checks these files in CI: the
image is pinned by digest, the pod is non-root with a read-only root, the
Service and NetworkPolicy open only 53, the update ACL names exactly the
CNAME targets in the table in step 4, and the two issuers share one solver.

## Design notes

- **Authoritative only.** Knot has no resolver, answers REFUSED for names
  outside its zone, and has no transfer ACL, so AXFR is refused.
- **Updates.** One ACL per cluster. The hub's: key `acme-dns-tsig`, `update-type: [TXT]`,
  `update-owner: name` with `update-owner-match: equal` on `hive`, `lke-hive`
  and `dibs` (relative, so Knot appends the zone name). A valid key still
  cannot write the SOA, the NS, any other type or any other name.
- **One key per cluster.** The LKE cluster's key `acme-dns-tsig-lke` may write TXT
  on `lke-hive` only, so it cannot answer the challenges for `hive.hivecommons.dev`,
  `*.hive.hivecommons.dev` or `dibs.hivecommons.dev`. `lke-hive` validates
  `*.lke.hive.hivecommons.dev`, which the hub certificate also covers: the holder
  of the LKE key can obtain a certificate for that name, and can delete the hub's
  pending challenge record there, which fails the hub certificate's renewal.
  Knot loads both keys from `/secret/*.conf`.
- **Rate limiting.** `mod-rrl`, 100 UDP responses per second with slip 2, so the
  open server is useless for reflection. The load balancer replaces the client
  address, so this is a total for the server, not a limit per client. TCP is
  not limited, and a truncated reply sends a real resolver there.
- **No persistence, on purpose.** The zone file is seeded from the ConfigMap
  into an `emptyDir` at every start, with no journal. Only the short-lived
  challenge TXT records are lost on a restart; cert-manager re-creates a
  challenge it has not finished, and a finished one no longer needs its
  record. A PVC would add a zonal volume and a moving part for nothing.
- **One replica, `Recreate`.** Two pods behind one IP would each hold a
  different half of the in-flight records.
- **Pod hardening.** Runs as the image's `knot` user (53:53), all capabilities
  dropped, read-only root filesystem, RuntimeDefault seccomp, no service
  account token. It binds 53 through the namespaced safe sysctl
  `net.ipv4.ip_unprivileged_port_start=53`. The namespace enforces the
  `restricted` Pod Security level.
- **NetworkPolicy.** Ingress 53/udp and 53/tcp from anywhere, no egress. It is
  enforced only if the cluster runs a NetworkPolicy engine (Calico on OKE);
  check with `kubectl get pods -A | grep -i calico`. Without one it is inert,
  and the load balancer's network security group is the only network boundary.
- **Load balancer.** `oci.oraclecloud.com/load-balancer-type: nlb` (a network
  load balancer passes UDP). The CCM accepts only
  `security-list-management-mode: None` for a UDP Service, so 53/udp and 53/tcp
  are opened by a network security group attached to this load balancer alone.
  Do not open them in the subnet's security list: the hub ingress, the workers
  and the Kubernetes API share that list, and an update replaces all its rules.
  `is-preserve-source: "false"` makes traffic reach the nodes from the load
  balancer's subnet, which they already accept. The CCM turns UDP and TCP on the
  same port into one `TCP_AND_UDP` listener, and takes the reserved IP from
  `spec.loadBalancerIP`.
- **Names taken under hive.hivecommons.dev.** The delegation makes the labels
  `acme` and `ns-acme` unusable as hive hosts: they no longer fall under the
  `*.hive.hivecommons.dev` wildcard.

## Runbook

Every command runs against the hub cluster. Set the context once:

```sh
export KUBECONTEXT=hive-oke
alias k='kubectl --context "$KUBECONTEXT"'
cd src/deploy/hive-oke/acme-dns
```

### 1. Create the TSIG Secrets

The hub's key lives in two Secrets: `acme-dns/acme-dns-tsig` (key
`tsig-key.conf`, a Knot `key:` section) and `cert-manager/acme-dns-tsig` (key
`tsig-secret`, the bare base64 secret). The LKE cluster's key is one Secret
here, `acme-dns/acme-dns-tsig-lke`, with both entries. For each key a one-shot
Job generates it inside the cluster and writes the Secrets, so the key never
reaches a workstation. The Job's service account can only create Secrets, not
read them, and is deleted with the Job:

```sh
k apply -f namespace.yaml
k apply -f tsig-bootstrap.yaml
k -n acme-dns wait --for=condition=complete job/tsig-bootstrap --timeout=2m
k delete -f tsig-bootstrap.yaml
k apply -f lke/tsig-bootstrap-lke.yaml       # the LKE cluster's key; the server mounts both
k -n acme-dns wait --for=condition=complete job/tsig-bootstrap-lke --timeout=2m
k delete -f lke/tsig-bootstrap-lke.yaml
k -n acme-dns get secret acme-dns-tsig
k -n cert-manager get secret acme-dns-tsig
```

`cert-manager` must be cert-manager's cluster
resource namespace (the default); ClusterIssuers read Secrets only from there.

Rotating the hub's key: delete both of its Secrets, run the same block without
the three `tsig-bootstrap-lke` lines (that Job fails while its Secret
exists), then `k -n acme-dns rollout restart deploy/acme-dns`. Do it while no
challenge is pending (`k get challenge -A`). The LKE key is rotated as described
at the end of "LKE cluster".

### 2. Apply the server

Create the network security group once, in the load balancer subnet's VCN, with
two stateful ingress rules from `0.0.0.0/0`: UDP 53 and TCP 53 (`oci network nsg
create`, then `oci network nsg rules add`). The live one is named
`hive-acme-dns`. Then:

```sh
k apply -k .
P=oci-network-load-balancer.oraclecloud.com
k -n acme-dns annotate svc acme-dns --overwrite \
  "$P/subnet=<OCID of the public load balancer subnet>" \
  "$P/oci-network-security-groups=<OCID of hive-acme-dns>"
k -n acme-dns rollout status deploy/acme-dns
k -n acme-dns logs deploy/acme-dns          # no errors; "loaded" for the zone
k -n acme-dns get svc acme-dns -o wide      # EXTERNAL-IP 129.80.107.104
```

After a pod restart the public IP can take up to a minute to answer again, until
the load balancer's health check passes.

If the Service stays `<pending>`, `k -n acme-dns describe svc acme-dns` shows
the CCM's reason (the usual ones: the IP is not a reserved public IP in this
region, a missing subnet annotation, or the CCM cannot read its compartment). If the pod is rejected,
`k -n acme-dns get events` names the Pod Security or sysctl problem.

If an earlier, never-used issuer from #18665 exists, remove it:
`k delete clusterissuer letsencrypt-dns01-rfc2136 --ignore-not-found`.

### 3. Verify the server directly (before any DNS record exists)

```sh
dig @129.80.107.104 SOA acme.hive.hivecommons.dev +norec      # aa flag, SOA ns-acme.hive.hivecommons.dev.
dig @129.80.107.104 SOA acme.hive.hivecommons.dev +tcp +norec # same over TCP
dig @129.80.107.104 NS  acme.hive.hivecommons.dev +short      # ns-acme.hive.hivecommons.dev.
dig @129.80.107.104 A   example.com                           # REFUSED, no "ra" flag: no recursion
dig @129.80.107.104 AXFR acme.hive.hivecommons.dev            # Transfer failed / REFUSED
```

Then a TSIG update with the real key. This builds an `nsupdate` key file from
the cert-manager Secret in a private temporary directory and deletes it
afterwards:

```sh
(
  umask 077
  D=$(mktemp -d)
  trap 'rm -rf "$D"' EXIT
  kubectl --context "$KUBECONTEXT" -n cert-manager get secret acme-dns-tsig \
    -o jsonpath='{.data.tsig-secret}' | base64 -d > "$D/s"
  { printf 'key "acme-dns-tsig" {\n  algorithm hmac-sha256;\n  secret "'; cat "$D/s"; printf '";\n};\n'; } > "$D/k"

  # Allowed: TXT on a delegated name. Expect no error.
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate add hive.acme.hive.hivecommons.dev 60 TXT "nsupdate-test"\nsend\n' | nsupdate -k "$D/k"
  dig @129.80.107.104 TXT hive.acme.hive.hivecommons.dev +short   # "nsupdate-test"
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate delete hive.acme.hive.hivecommons.dev TXT "nsupdate-test"\nsend\n' | nsupdate -k "$D/k"

  # Refused: another name, another type, and no key at all. Each must print REFUSED.
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate add other.acme.hive.hivecommons.dev 60 TXT "x"\nsend\n' | nsupdate -k "$D/k"
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate add hive.acme.hive.hivecommons.dev 60 A 192.0.2.1\nsend\n' | nsupdate -k "$D/k"
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate add hive.acme.hive.hivecommons.dev 60 TXT "x"\nsend\n' | nsupdate

  # Clean-up in case any of the three was wrongly accepted (that is a bug in
  # the ACL: stop and fix it). A pod restart also clears them.
  printf 'server 129.80.107.104 53\nzone acme.hive.hivecommons.dev\nupdate delete other.acme.hive.hivecommons.dev TXT\nupdate delete hive.acme.hive.hivecommons.dev A\nupdate delete hive.acme.hive.hivecommons.dev TXT "x"\nsend\n' | nsupdate -k "$D/k"
)
```

`k -n acme-dns logs deploy/acme-dns` shows each update as accepted or denied.

### 4. Add the five records in the Netlify zone for hivecommons.dev

The maintainers add these in Netlify DNS themselves (no LFX request). TTL 3600
is fine; they are never edited again.

| Type  | Name                                       | Value                                 |
|-------|--------------------------------------------|---------------------------------------|
| A     | `ns-acme.hive.hivecommons.dev`             | `129.80.107.104`                      |
| NS    | `acme.hive.hivecommons.dev`                | `ns-acme.hive.hivecommons.dev`        |
| CNAME | `_acme-challenge.hive.hivecommons.dev`     | `hive.acme.hive.hivecommons.dev`      |
| CNAME | `_acme-challenge.lke.hive.hivecommons.dev` | `lke-hive.acme.hive.hivecommons.dev`  |
| CNAME | `_acme-challenge.dibs.hivecommons.dev`     | `dibs.acme.hive.hivecommons.dev`      |

In the Netlify UI the host field is relative to `hivecommons.dev`
(`ns-acme.hive`, `acme.hive`, `_acme-challenge.hive`, `_acme-challenge.lke.hive`,
`_acme-challenge.dibs`). Remove any old `_acme-challenge` TXT records for these
names: a CNAME cannot coexist with other records on the same name.

Check against the authoritative servers, not a cache:

```sh
NS=$(dig NS hivecommons.dev +short | head -1)
dig @"$NS" A     ns-acme.hive.hivecommons.dev +short              # 129.80.107.104
dig @"$NS" NS    acme.hive.hivecommons.dev +norec                  # delegation in AUTHORITY
dig @"$NS" CNAME _acme-challenge.hive.hivecommons.dev +short       # hive.acme.hive.hivecommons.dev.
dig @"$NS" CNAME _acme-challenge.lke.hive.hivecommons.dev +short   # lke-hive.acme.hive.hivecommons.dev.
dig @"$NS" CNAME _acme-challenge.dibs.hivecommons.dev +short       # dibs.acme.hive.hivecommons.dev.
dig @1.1.1.1 SOA acme.hive.hivecommons.dev +short                  # resolves end to end through the delegation
```

### 5. Apply the staging issuer

```sh
k apply -f cert-manager/clusterissuer-letsencrypt-rfc2136-staging.yaml
k get clusterissuer letsencrypt-rfc2136-staging    # READY True (ACME account registered)
```

The Cloudflare issuer `letsencrypt-dns01` is untouched, and so is every
Certificate that uses it.

### 6. Staging test issuance

```sh
k apply -f test/certificate-staging.yaml
k -n acme-dns get certificate -w                  # until READY True
k -n acme-dns get challenge                       # in another terminal, while it runs
```

The test certificate carries the production certificate's own names
(`hive.hivecommons.dev`, `*.hive.hivecommons.dev`, `*.lke.hive.hivecommons.dev`,
`dibs.hivecommons.dev`), so it uses exactly its three challenge names,
including two TXT values at once on `hive.acme.hive.hivecommons.dev`, with no
extra DNS record and no wider ACL. A single throwaway host such as `test-acme.hive.hivecommons.dev`
would be validated at its own `_acme-challenge.test-acme...` name, which has
no CNAME into the zone. If a challenge sticks, `k -n acme-dns describe
challenge` shows the reason (a REFUSED from Knot points at the key or the ACL;
"no configured challenge solvers" at the issuer selector).

Clean up when it is Ready:

```sh
k delete -f test/certificate-staging.yaml
k -n acme-dns delete secret test-acme-rfc2136-staging-tls
```

### 7. Switch hive-wildcard-tls to RFC 2136 and force a renewal

Well before 2027-01-08:

```sh
k apply -f cert-manager/clusterissuer-letsencrypt-rfc2136.yaml
k get clusterissuer letsencrypt-rfc2136           # READY True
k -n hive-hub get certificate hive-wildcard-tls -o jsonpath='{.spec.issuerRef}{"\n"}'   # note the old issuer
k -n hive-hub patch certificate hive-wildcard-tls --type merge \
  -p '{"spec":{"issuerRef":{"kind":"ClusterIssuer","name":"letsencrypt-rfc2136"}}}'
cmctl renew -n hive-hub hive-wildcard-tls --context "$KUBECONTEXT"
k -n hive-hub get certificate hive-wildcard-tls -w  # READY True with a new revision
k -n hive-hub get secret hive-wildcard-tls -o jsonpath='{.data.tls\.crt}' \
  | base64 -d | openssl x509 -noout -text | grep -E 'Serial|Not After|Issuer:|DNS:' -A1
```

Changing `issuerRef` already makes cert-manager re-issue; `cmctl renew` just
makes it immediate. The new Not After is about 90 days out, and the SANs are
unchanged. To roll back (the Cloudflare issuer is still there until step 9):

```sh
k -n hive-hub patch certificate hive-wildcard-tls --type merge \
  -p '{"spec":{"issuerRef":{"kind":"ClusterIssuer","name":"letsencrypt-dns01"}}}'
```

### 8. Confirm the hub ingress and mail STARTTLS serve the new certificate

Compare each serial with the Secret's from step 7. Run the port 25 check from
a host whose outbound 25 is not blocked:

```sh
for h in hive.hivecommons.dev dibs.hivecommons.dev; do
  openssl s_client -connect "$h:443" -servername "$h" </dev/null 2>/dev/null \
    | openssl x509 -noout -serial -enddate
done
MX=$(dig MX hive.hivecommons.dev +short | awk '{print $2}' | head -1)
openssl s_client -starttls smtp -connect "${MX%.}:25" -servername "${MX%.}" </dev/null 2>/dev/null \
  | openssl x509 -noout -serial -enddate
```

The mail receiver reads a synced copy of the Secret (`HIVE_MX_TLS_CERT`,
re-read when the file changes). If it still shows the old serial, find the
copy (`k get secret -A --field-selector type=kubernetes.io/tls | grep -i
wildcard`) and check whatever syncs it before restarting the receiver.

### 9. Remove the Cloudflare solver

Only after step 8 passes. First make sure nothing else still uses the old
issuer:

```sh
k get certificate -A -o json | jq -r '.items[] | select(.spec.issuerRef.name=="letsencrypt-dns01") | .metadata.namespace + "/" + .metadata.name'
k get ingress -A -o json | jq -r '.items[] | select(.metadata.annotations["cert-manager.io/cluster-issuer"]=="letsencrypt-dns01") | .metadata.namespace + "/" + .metadata.name'
```

Repoint anything listed to `letsencrypt-rfc2136` (a name outside
`hive.hivecommons.dev` and `dibs.hivecommons.dev` needs its own CNAME and ACL
entry first). Then note the token Secret's name, delete the issuer and the
Secret, and revoke the token in Cloudflare:

```sh
k get clusterissuer letsencrypt-dns01 -o jsonpath='{..cloudflare.apiTokenSecretRef.name}{"\n"}'
k delete clusterissuer letsencrypt-dns01
k -n cert-manager delete secret <name printed above>
```

Done when `hive-wildcard-tls` has renewed through `letsencrypt-rfc2136` and no
Cloudflare issuer or token remains.

## LKE cluster

The LKE cluster has its own certificate, `hive-hub/hive-wildcard-tls` for
`*.lke.hive.hivecommons.dev`, which its ingress serves by default. It uses the
same DNS server and the CNAME `_acme-challenge.lke.hive.hivecommons.dev` from
step 4, with its own TSIG key from step 1. Set the second context, and check
that it is the cluster you mean, before copying the key:

```sh
export LKECONTEXT=<LKE context>
alias l='kubectl --context "$LKECONTEXT"'
l get nodes -o jsonpath='{.items[0].spec.providerID}{"\n"}'   # linode://...
```

Copy only the `tsig-secret` entry, cluster to cluster. Nothing is printed or
written to disk. `create`, unlike `apply`, leaves no second copy of the value in
an annotation:

```sh
k -n acme-dns get secret acme-dns-tsig-lke -o json \
  | jq -c '{apiVersion,kind,type,metadata:{name:.metadata.name,namespace:"cert-manager"},data:{"tsig-secret":.data["tsig-secret"]}}' \
  | l create -f - -o name
```

Staging first:

```sh
l apply -f lke/clusterissuer-letsencrypt-rfc2136-staging.yaml
l apply -f lke/certificate-staging.yaml
l -n cert-manager get certificate test-acme-rfc2136-staging -w   # until READY True
l delete -f lke/certificate-staging.yaml
l -n cert-manager delete secret test-acme-rfc2136-staging-tls
```

Then production, which re-issues at once:

```sh
l apply -f lke/clusterissuer-letsencrypt-rfc2136.yaml
l -n hive-hub patch certificate hive-wildcard-tls --type merge \
  -p '{"spec":{"issuerRef":{"kind":"ClusterIssuer","name":"letsencrypt-rfc2136"}}}'
l -n hive-hub get certificate hive-wildcard-tls -w
openssl s_client -connect <hosted hive>.lke.hive.hivecommons.dev:443 \
  -servername <hosted hive>.lke.hive.hivecommons.dev </dev/null 2>/dev/null \
  | openssl x509 -noout -serial -enddate
```

Remove that cluster's Cloudflare issuer as in step 9. The hub's certificate also
covers `*.lke.hive.hivecommons.dev`, so both clusters write the same challenge
name. Do not force both renewals at the same time.

To rotate the LKE key, delete the Secret on both clusters, run its Job from step
1, copy it again and restart the server.
