# Restricting a Bob agent

This guide shows how to confine an IBM Bob (`backend: bob`) agent that runs
Hive TaskWorkflow steps: which commands it may run, which MCP tools it may
call, which namespace its sandbox Job can touch, and which hosts it can reach.
It covers the hub path (agents Hive launches itself). Bob's tier is unchanged
by this guide, see [backend support tiers](backend-support-tiers.md#bob-and-the-t2-bar).

## MCP tools for a Bob step

Hive writes `<agent work dir>/.bob/mcp.json` at launch from the agent's
`connections` entries of `type: mcp`. Bob reads that file as workspace MCP
configuration, so each agent sees only its own servers.

```yaml
agents:
  ace-e2e:
    backend: bob
    connections:
      - name: jenkins
        type: mcp
        uri: "stdio:///usr/local/bin/mcp-jenkins --stdio"
        auth: { type: env, env_var: JENKINS_TOKEN }
      - name: tekton
        type: mcp
        uri: "https://tekton-mcp.example.com/mcp"
        auth: { type: env, env_var: TEKTON_TOKEN }
```

| `uri` | Bob entry |
|---|---|
| `https://...` or `http://...` | `{"url": "<uri>"}` (Streamable HTTP), plus `headers.Authorization: "Bearer ${env:VAR}"` for `auth.type: env` |
| `stdio:///path/to/bin arg1` | `{"command": "/path/to/bin", "args": ["arg1"]}`, plus `env.VAR: "${env:VAR}"` for `auth.type: env` |

Secrets are never written to disk. Bob expands `${env:VAR}` from its own
process environment, and Hive already exports the variable named by
`auth.env_var` into the agent session from the hive pod environment (mount it
from a Kubernetes Secret). A URI with embedded credentials is skipped, and the
per-launch hive-task MCP connection is not written because its URI carries a
launch token. Bob has no SSE transport, so use `https://` Streamable HTTP or
stdio servers.

A stdio server such as Jenkins must exist in the image or on the agent path;
Hive does not install it.

## Deny rules for commands and MCP tools

Bob has no deny-tool launch flag. Hive translates the agent's `tools` rules
into Bob's own settings:

```yaml
    tools:
      rules:
        - { pattern: "Bash(kubectl delete:*)", action: deny }
        - { pattern: "Bash(oc adm:*)", action: deny }
        - { pattern: "mcp__jenkins__delete_job", action: deny }   # one tool
        - { pattern: "mcp__tekton", action: deny }                 # whole server
        - { pattern: "mcp__jenkins__get_build", action: allow }    # auto-approve
```

- `Bash(<prefix>:*)` becomes a `deniedCommands` entry. Bob matches whole words
  as a prefix, and documents denied commands as refused even under
  auto-approve, which is how Hive launches Bob.
- `mcp__<server>__<tool>` becomes `disabledTools` on that server in `mcp.json`;
  `mcp__<server>` sets `disabled: true`; an `allow` rule becomes `alwaysAllow`.
- Hive always denies the host-state family (`sudo`, `pkexec`, `doas`, `su`,
  `rpm-ostree`, `bootc`, `ostree`, `grubby`, `bootctl`, `efibootmgr`) for Bob.
  Set `HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE=1` on the hive process to opt out.

Bob reads `deniedCommands` only from its global settings, which every Bob agent
normally shares through the `~/.bob/settings` bridge. An agent with deny rules
therefore gets a private copy of that directory (shared settings plus its deny
list, marked with `.hive-restricted`). Removing the rules restores the shared
bridge at the next launch. The shared settings file is never edited for this.
The private copy is written with the shared file's group-writable mode (`0664`)
on every launch, because Bob rewrites it at startup as the agent's UID and a
hive that runs unprivileged cannot hand the file to that UID.

Limits to know about: deny rules are a command-name and tool-name floor, not a
filesystem boundary. A command not on the list, or reached through another
program, is not blocked. Path confinement is still the container or sandbox
Job (below).

## Scope the sandbox Job to one namespace

Run Bob in the Job runtime so it is boxed by a container, and give the Job its
own ServiceAccount that can do nothing outside its namespace:

```yaml
agent_sandbox:
  job:
    service_account: ace-bob-job
```

```yaml
apiVersion: v1
kind: ServiceAccount
metadata: { name: ace-bob-job, namespace: ace-e2e }
automountServiceAccountToken: false
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role            # namespaced, never ClusterRole
metadata: { name: ace-bob-job, namespace: ace-e2e }
rules:
  - apiGroups: ["tekton.dev"]
    resources: ["pipelineruns", "taskruns"]
    verbs: ["get", "list", "create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: { name: ace-bob-job, namespace: ace-e2e }
subjects: [{ kind: ServiceAccount, name: ace-bob-job, namespace: ace-e2e }]
roleRef: { kind: Role, name: ace-bob-job, apiGroup: rbac.authorization.k8s.io }
```

Only grant the verbs the workflow needs. If a step must call the Kubernetes
API, set `automountServiceAccountToken: true` on that account and keep the Role
as narrow as above.

## Egress allowlist for Jenkins and a registry

Hive's per-Job NetworkPolicy only restricts ingress. Add an egress policy that
selects the Job pods with a label you set in `agent_sandbox.job.pod_labels`
(see [sandbox isolation](sandbox-isolation.md#running-sandboxed-kicks-as-kubernetes-jobs)):

```yaml
agent_sandbox:
  job:
    pod_labels:
      example.com/egress: ace-bob
```

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: ace-bob-egress, namespace: hive-system }
spec:
  podSelector:
    matchLabels: { example.com/egress: ace-bob }
  policyTypes: [Egress]
  egress:
    - to:                                   # DNS
        - namespaceSelector: {}
          podSelector: { matchLabels: { k8s-app: kube-dns } }
      ports: [{ port: 53, protocol: UDP }, { port: 53, protocol: TCP }]
    - to:                                   # hive pod (bridge, port 8477 is ingress on the Job)
        - podSelector: { matchLabels: { app: hive } }
    - to: [{ ipBlock: { cidr: 10.20.30.0/24 } }]   # Jenkins
      ports: [{ port: 443, protocol: TCP }]
    - to: [{ ipBlock: { cidr: 10.20.40.0/24 } }]   # image registry
      ports: [{ port: 443, protocol: TCP }]
    - to: [{ ipBlock: { cidr: 0.0.0.0/0 } }]        # Bob API endpoint: pin to its published range
      ports: [{ port: 443, protocol: TCP }]
```

NetworkPolicy matches IP ranges, not host names. Replace the example CIDRs with
your Jenkins and registry addresses, and tighten or drop the last rule once you
know the Bob API range. Kubernetes policies are additive, so no other policy may
select these pods with a broader egress rule. OVN-Kubernetes and Cilium also
offer FQDN-based egress policies if you need host names.

## Command guard hook (local path and workspace)

Bob's `deniedCommands` is documented only in the global `~/.bob/settings`, and
third-party reports say prefix matching can be bypassed with `bash -c` or
`xargs`. Hive therefore also writes a `PreToolUse` lifecycle hook into the
workspace `.bob/settings.json`. The hook runs `hive-bob-guard check`, which
parses the command (nested shells, `xargs`, `env`, `sudo`, `timeout`, `find
-exec`, chains, pipes, `$(...)`, heredocs fed to a shell) and exits 2 to block.
The same code serves the hub path (per-agent HOME settings plus the work dir)
and the contributor local path and container (`hive-bob-guard install`).

It fails closed: an unparseable, oversized or dynamic command word is denied, a
missing or crashing guard binary blocks through `|| exit 2`, an unwritable
settings file refuses the launch, and commands that edit `.bob/settings*` or
`.bob/hooks` are denied so the agent cannot remove its own guard.

The guard also checks command text and the `file_path`, `path` and
`notebook_path` inputs of file tools for literal credential and token paths,
including spellings with extra slashes, `.` or `..`.
This includes paths written directly in `python -c` source. The guard cannot
resolve symlinks, globs, paths assembled at runtime or paths relative to a
preceding `cd`. It does not parse interpreter code, scripts passed to `bash`, stdin
from a file or long-option aliases such as `rm --recursive --force`.
Workspace hooks load only in trusted folders. With `security.folderTrust` on,
Bob silently skips them in untrusted folders. The guard is a command-name
floor, not a filesystem boundary.
None of this has been run against a live Bob by Hive: see
[Bob guard validation](bob-guard-validation.md).

## What is verified

The `mcp.json` layout, `${env:VAR}` expansion and the `deniedCommands` and
`disabledTools` keys match Bob Shell 2.0.5, the version the Hive image pins,
and `bob mcp list` reads the generated file. Unit tests cover the translation
and the settings handling. An end-to-end run of a denied command through a live
Bob session needs a Bob API key and has not been run. The workspace guard hook is covered by unit tests of its decision logic and generated settings, and has the same gap: it needs the validation kit run against a real Bob.
