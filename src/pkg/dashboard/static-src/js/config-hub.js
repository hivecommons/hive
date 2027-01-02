    function renderGovHub(hub) {
      const dashUrl = hub.dashboard_url || window.location.origin || '';
      const snapUrl = hub.snapshot_url || (hub.auto_snapshot && dashUrl ? dashUrl.replace(/\/$/, '') + '/snapshot' : '');
      const disabledRepos = hub.disabled_repos || [];
      const repos = (_configState.data.repos || []).map(function(r) {
        const name = contribRepoShortName(r);
        const enabled = contribRepoMatchingDisabledEntries(r, disabledRepos).length === 0;
        return {name: name, full: r, enabled: enabled};
      });
      const rawDisabledRepos = hub.disabled_repos_raw || disabledRepos;
      const tiers = ['newcomer', 'contributor', 'trusted', 'merger', 'advisor'];
      const denyLabels = (hub.contribute_deny_labels || []);
      const denyTitles = (hub.contribute_deny_titles || []);
      const denyAuthors = (hub.contribute_deny_authors || []);
      const allowModels = (hub.contribute_allow_models || []);
      const frameAncestors = (hub.snapshot_frame_ancestors || []);
      const rejectUnknownModels = hub.contribute_reject_unknown_models || false;
      // #24110: readable names shown to contributors, the request link, and
      // where the names and patterns have drifted apart (server-computed).
      const acceptedModelNamesText = (hub.contribute_accepted_model_names || []).join('\n');
      const modelPreferenceText = (hub.contribute_model_preference || []).join('\n');
      const modelRequestURL = hub.contribute_model_request_url || '';
      const modelNamesUnmatched = hub.contribute_accepted_model_names_unmatched || [];
      const modelPatternsUncovered = hub.contribute_allow_models_without_display_name || [];
      const modelNamesWarning = hub.contribute_model_names_warning || '';
      const minEffort = hub.contribute_min_reasoning_effort || '';
      const rejectUnknownEffort = hub.contribute_reject_unknown_effort || false;
      const effortLadder = hub.contribute_reasoning_effort_ladder || ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'];
      const effortFloorOptions = contributeEffortFloorOptions(effortLadder, minEffort);
      const delegatableRoles = (hub.contribute_delegatable_roles || ['scanner','quality','outreach']).map(function(r) { return String(r || '').toLowerCase(); });
      // Clanker-run hive agents: a separate, stricter path that ships empty.
      // The choice list comes from the server (every configured agent role
      // except supervisor), never from a hardcoded set here.
      const clankerRoles = (hub.clanker_agent_roles || []).map(function(r) { return String(r || '').toLowerCase(); });
      const clankerGrants = Array.isArray(hub.clanker_agent_grants) ? hub.clanker_agent_grants : [];
      const clankerAvailable = (hub.clanker_agent_roles_available || []);
      // Live runners per login and role, so a grant's cap can be read next to
      // what it is currently admitting.
      const clankerRunners = (hub.clanker_agent_runners && typeof hub.clanker_agent_runners === 'object') ? hub.clanker_agent_runners : {};
      const clankerRunning = function(login, role) {
        const perRole = clankerRunners[String(login || '').toLowerCase()];
        if (!perRole || typeof perRole !== 'object') return 0;
        return Math.max(0, Math.floor(Number(perRole[String(role || '').toLowerCase()]) || 0));
      };
      // Which roles have work a ClankeR can actually be handed (a review or
      // issue lane) and which have none, with the server's reason. A role with
      // no lane is marked so an operator does not grant a role that sits idle.
      const clankerLanes = (hub.clanker_agent_role_lanes || {});
      // Permitted roles the choice list no longer offers. An ORPHAN is a role
      // whose agent was removed after it was permitted: it admits nobody and
      // stays listed, ticked, so it can be cleared (unticking drops its grants
      // too). Any other permitted role outside the list (the external
      // hive-doctor role) needs no resident agent.
      const clankerOrphans = (hub.clanker_agent_orphans && typeof hub.clanker_agent_orphans === 'object') ? hub.clanker_agent_orphans : {};
      const clankerOrphanRoles = (Array.isArray(clankerOrphans.roles) ? clankerOrphans.roles : []).map(function(r) { return String(r || '').toLowerCase(); });
      const clankerAvailableSet = clankerAvailable.map(function(r) { return String(r || '').toLowerCase(); });
      const clankerUnlisted = clankerRoles.filter(function(r) { return r && clankerAvailableSet.indexOf(r) === -1; });
      const clankerNever = (hub.clanker_agent_roles_never_runnable && typeof hub.clanker_agent_roles_never_runnable === 'object') ? hub.clanker_agent_roles_never_runnable : {};
      const clankerNeverNames = Object.keys(clankerNever).sort();
      const helpLinksText = (hub.contribute_help_links || []).map(function(l) { return (l.label || '') + ' | ' + (l.url || ''); }).join('\n');
      const privilegedDelegatableRoles = ['ci-maintainer', 'sec-check', 'architect'];
      // Filter modes: 'allow' = only matching pass; 'deny' (default) = matching skipped.
      const titlesMode = (hub.contribute_titles_mode === 'allow') ? 'allow' : 'deny';
      const authorsMode = (hub.contribute_authors_mode === 'allow') ? 'allow' : 'deny';
      const labelsMode = (hub.contribute_labels_mode === 'allow') ? 'allow' : 'deny';
      // Read-only, runtime-derived — never sent back on save (markDirty is
      // never wired to this field). See podNamespace() in
      // pkg/dashboard/pod_namespace.go for how the hub API resolved it
      // (POD_NAMESPACE downward-API env, else NAMESPACE, else the
      // service-account namespace file). Omitted entirely when unknown
      // (running outside a cluster, or an old spoke build with no
      // POD_NAMESPACE wired) rather than showing a blank/"undefined" line —
      // this is the spoke-side complement to the hive.kubestellar.io/*
      // namespace labels the hub stamps onto this same namespace at
      // provision/claim/assign time.
      const namespaceRow = hub.namespace ? `
        <div class="config-field">
          <label>Namespace ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Namespace', `The Kubernetes namespace this hive's pod runs in. The hive's name can change; the namespace cannot, once created. The hive.kubestellar.io/* labels on it map it back to this hive.`)}</label>
          <input type="text" value="${esc(hub.namespace)}" readonly disabled style="opacity:0.7">
        </div>` : '';
      return `
        ${namespaceRow}
        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.enabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="enabled"></div>
          <span class="config-toggle-label">Hub Enabled ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Hub Enabled', `The hub is the central service that lists hives and relays them shared settings. Register this hive with the central hub at hive.hivecommons.dev so it appears in the public registry.`)}</span>
        </div>
        <div class="config-field">
          <label>Hub URL ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Hub URL', `Where this hive sends its heartbeats and task status. A heartbeat is the regular report a hive sends the hub.`)}</label>
          <input type="text" value="${esc(hub.url || '')}" data-change-action="markDirty" data-arg0="hub" data-arg1="url" data-arg-types="s,s,v">
        </div>
        ${renderHubDashboardURLField(hub, dashUrl)}
        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.is_public ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="is_public"></div>
          <span class="config-toggle-label">Public ${settingHelpMark('hub-deployment', 'registering-spokes-to-your-hub', 'Public', `Show this hive on the public hub registry.`)}</span>
        </div>

        <hr style="border-color:var(--border);margin:var(--sp-6) var(--sp-0)">
        <h4 style="font-size:var(--fs-base);color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-4)">Telemetry</h4>
        <div class="config-field" id="hub-telemetry-omit">
          <label>Withheld from hub heartbeat ${settingHelpMark('telemetry', 'withholding-heartbeat-identifiers', 'Withheld from hub heartbeat', `Set hub.heartbeat_omit in hive.yaml to withhold identifier classes from the heartbeat and task-status push. Upgrade and config delivery keep working; the hub simply shows less.`)}</label>
          ${renderHubTelemetryOmit(hub.heartbeat_omit)}
        </div>
        <hr style="border-color:var(--border);margin:var(--sp-6) var(--sp-0)">
        <h4 style="font-size:0.8rem;color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-4)">Auto-update</h4>
        <div class="config-toggle" id="hub-autoupdate-toggle-row">
          <div class="config-toggle-switch ${hub.auto_upgrade ? 'on' : ''}" id="hub-autoupdate-toggle" data-action="toggleConfigSwitch" data-section="hub" data-key="auto_upgrade"></div>
          <span class="config-toggle-label">Automatic Updates <span id="hub-autoupdate-managed-by"></span>${settingHelpMark('settings', 'hub', 'Automatic Updates', `When on, this hive is rolled forward to new versions automatically on the configured schedule. When off, upgrades are applied manually from the version chip at the bottom of the sidebar. On a hub-managed hive the hub owns this setting and the switch is read-only.`)}</span>
        </div>
        <div class="config-field">
          <label>Update schedule ${settingHelpMark('settings', 'hub', 'Update schedule', `How often this hive's auto-updates happen, as the hub reports on every heartbeat. A spoke is a hive connected to a hub. "Unknown" means the hub has not told this spoke its schedule yet.`)}</label>
          <div style="font-size:0.78rem;color:var(--text)" id="hub-autoupdate-schedule">${esc(autoUpdatePeriodLabel(hub.auto_upgrade_mode))}</div>
        </div>
        <div id="hub-autoupdate-status" style="margin-top:var(--sp-3);font-size:0.78rem;color:var(--muted)">Loading auto-update status…</div>

        <hr style="border-color:var(--border);margin:var(--sp-6) var(--sp-0)">
        <h4 style="font-size:0.8rem;color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-4)">Snapshot</h4>
        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.auto_snapshot ? 'on' : ''}" data-action="toggleAutoSnapshot" data-arg-types="t" data-section="hub" data-key="auto_snapshot"></div>
          <span class="config-toggle-label">Auto-generate &amp; Publish Snapshot ${settingHelpMark('snapshots', '', 'Auto-generate & Publish Snapshot', `Generate a read-only snapshot at /snapshot every 15 min. When off, you can set a custom preview URL below.`)}</span>
        </div>
        <div class="config-field">
          <label>Snapshot / Preview URL ${settingHelpMark('snapshots', '', 'Snapshot / Preview URL', `${hub.auto_snapshot ? 'Auto-generated from Dashboard URL. Read-only while auto-publish is on.' : 'Enter a custom preview URL (e.g. your own static dashboard). Sent to hub as the Preview link.'}`)}</label>
          <input type="text" id="hub-snapshot-url" value="${esc(snapUrl)}" data-change-action="markDirty" data-arg0="hub" data-arg1="snapshot_url" data-arg-types="s,s,v" ${hub.auto_snapshot ? 'disabled style="opacity:0.5"' : ''} placeholder="${hub.auto_snapshot ? '' : 'https://your-site.com/dashboard-preview'}">
        </div>
        <div class="config-field">
          <label>Snapshot frame allowlist ${yamlHint('dashboard.snapshot_frame_ancestors[]')} ${settingHelpMark('snapshots', '', 'Snapshot frame allowlist', `Exact HTTPS origins allowed to embed the public read-only /snapshot page. Empty keeps frame-ancestors 'none' and X-Frame-Options: DENY. X-Frame-Options is dropped for /snapshot only when this list is non-empty. XFO cannot express allowlists, so it cannot allow some origins only.`)}</label>
          <div style="display:flex;flex-wrap:wrap;gap:var(--sp-2);margin-bottom:var(--sp-3)">${frameAncestors.map(function(o) { return '<span style="display:inline-flex;align-items:center;gap:var(--sp-2);padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);font-size:0.72rem;background:rgba(96,165,250,0.15);color:var(--blue);border:1px solid rgba(96,165,250,0.3)">' + esc(o) + ' <span data-action="removeHubFilter" data-arg0="snapshot_frame_ancestors" data-arg1="' + esc(o) + '" style="cursor:pointer;opacity:0.7">✕</span></span>';}).join('') || '<span class="muted-xs">No origins allowed — /snapshot cannot be framed.</span>'}</div>
          <textarea rows="3" style="width:100%;font-family:var(--font-mono);font-size:0.72rem;resize:vertical" placeholder="https://docs.projectbluefin.io" data-change-action="setSnapshotFrameAncestorsFromText" data-arg-types="v">${esc(frameAncestors.join('\n'))}</textarea>
          <span style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">One exact origin per line: <code>https://host</code> or <code>https://host:port</code>. Paths, http://, credentials, and wildcards are rejected.</span>
        </div>

        <hr style="border-color:var(--border);margin:var(--sp-6) var(--sp-0)">
        <h4 style="font-size:0.8rem;color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-4)">Contribute Work Queue <span id="hub-queue-count" style="font-size:0.72rem;padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);background:rgba(59,130,246,0.15);color:#60a5fa;border:1px solid rgba(59,130,246,0.3)">loading...</span></h4>

        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.contribute_suspended ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="contribute_suspended" style="${hub.contribute_suspended ? 'background:var(--red)' : ''}"></div>
          <span class="config-toggle-label" style="${hub.contribute_suspended ? 'color:var(--red);font-weight:600' : ''}">Suspend Contributions ${settingHelpMark('contributor-relay', '', 'Suspend Contributions', `Temporarily stop assigning tasks to contributors. Connected contributors stay online but idle.`)}</span>
        </div>

        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.contribute_wall_enabled ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="contribute_wall_enabled"></div>
          <span class="config-toggle-label">Contributor Wall ${settingHelpMark('contributor-relay', '', 'Contributor Wall', `Opt in to the public /contribute Operations wall. Off by default; posts are stored on the hub data volume and pruned by retention.`)}</span>
        </div>

        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.contribute_skip_assigned_to_others ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="contribute_skip_assigned_to_others"></div>
          <span class="config-toggle-label">Skip Issues Assigned to Others ${settingHelpMark('contributor-relay', '', 'Skip Issues Assigned to Others', `When on, the queue never serves an issue already assigned to another GitHub user. Contributors then cannot pick up work a maintainer has claimed. Mirrored on the /contribute Management &amp; Operations tab.`)}</span>
        </div>

        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.contribute_cooldown_enabled ? 'on' : ''}" data-action="toggleCooldownEnabled" data-arg-types="t" data-section="hub" data-key="contribute_cooldown_enabled"></div>
          <span class="config-toggle-label">Task Cooldown ${settingHelpMark('contributor-relay', '', 'Task Cooldown', `After a task ends with a merged or verified PR, its issue is held back. It stays out of the queue for the period below. The default is 168h, one week. This stops the issue being offered again at once. Turn off to disable cooldown gating entirely. Failure quarantine is separate and always on. Mirrored on the /contribute Management tab.`)}</span>
        </div>
        <div class="config-field" style="margin-left:44px" ${hub.contribute_cooldown_enabled ? '' : 'title="Enable Task Cooldown to edit the period"'}>
          <label>Cooldown Period (hours) ${settingHelpMark('contributor-relay', '', 'Cooldown Period (hours)', `The with-PR completion cooldown, in hours. 168 = one week (default). Range 1–8760.`)}</label>
          <input type="number" id="hub-cooldown-hours" min="1" max="8760" value="${hub.contribute_cooldown_hours || 168}" data-change-action="gh31" ${hub.contribute_cooldown_enabled ? '' : 'disabled style="opacity:0.5"'}>
        </div>

        <div class="config-field">
          <label for="hub-max-parallel-fixes">Fix budget: parallel fix sessions ${yamlHint('contribute.max_parallel_fixes')} ${settingHelpMark('contributor-relay', 'fix-pr-tasks', 'Fix budget', `A relay is a contributor's worker connection; it asks the hive for work and reports results. This caps the red-PR fix sessions one relay connection may run beside its primary session. The relay advertises its own count; the hub clamps to this. Default 2; 1 forces preempt mode. The cap is per connection, so several relays each hold that many. Queued fixes beyond capacity are served before new work: contributors clean up their mess before taking new stuff.`)}</label>
          <input type="number" id="hub-max-parallel-fixes" min="1" max="16" value="${hub.contribute_max_parallel_fixes || 2}" data-change-action="markDirty" data-arg0="hub" data-arg1="contribute_max_parallel_fixes" data-arg-types="s,s,N">
        </div>
        <div class="config-field">
          <label for="hub-min-focus-window">Fix budget: minimum focus window ${yamlHint('contribute.min_focus_window')}</label>
          <input type="text" id="hub-min-focus-window" value="${esc(hub.contribute_min_focus_window || '')}" placeholder="30m" data-change-action="markDirty" data-arg0="hub" data-arg1="contribute_min_focus_window" data-arg-types="s,s,w">
          <div class="config-help">In preempt mode, a fix may preempt the primary task. After that, the hive will not preempt again until the resumed task has run uninterrupted for this long. Go duration; default 30m.</div>
        </div>

        <div class="config-field">
          <label>Contributor Agent Roles ${settingHelpMark('contributor-trust-and-roles', 'delegated-clanker-agent-roles', 'Contributor Agent Roles', `Default roles scanner, quality, and outreach are always delegatable. Tick a privileged role to let owners assign it from a Contributor agent card. A Contributor agent is a contributor's worker on a relay; ClankeR is that relay's product name. The supervisor role is never delegatable.`)}</label>
          <div style="display:flex;flex-direction:column;gap:var(--sp-3)">
            ${['scanner','quality','outreach'].map(function(r) {
              return '<label style="display:flex;align-items:center;gap:var(--sp-4);font-size:0.78rem;color:var(--muted)" title="Default contributor role; always delegatable"><input type="checkbox" checked disabled> ' + r + ' <span style="font-size:0.65rem;color:var(--green)">always on</span></label>';
            }).join('')}
            ${privilegedDelegatableRoles.map(function(r) {
              const checked = delegatableRoles.includes(r);
              return '<label style="display:flex;align-items:center;gap:var(--sp-4);font-size:0.78rem"><input type="checkbox" ' + (checked ? 'checked ' : '') + 'data-change-action="toggleDelegatableAgentRole" data-arg0="' + r + '" data-arg-types="s,c"> ' + r + ' <span style="font-size:0.65rem;color:var(--muted)">Delegatable to contributors</span></label>';
            }).join('')}
          </div>
        </div>

        <div class="config-field" data-setting-key="hub.clanker_agent_roles">
          <label>ClankeR-run hive agent roles ${settingHelpMark('contributor-relay', 'clanker-run-hive-agents', 'ClankeR-run hive agent roles', `Which hive agent roles a contributor may run inside their ClankeR. The hive then reports that agent as running in the ClankeR, not in the hive. This path is separate from and stricter than Contributor Agent Roles above. A role delegatable to a contributor relay is still not runnable by a ClankeR. The scanner role is refused here by default, even though it is delegatable there. Both this list and the grants below ship empty. No contributor and no role is permitted until you tick a role here and add a grant for it below. The supervisor role is never runnable by a ClankeR.`)}</label>
          <span hidden data-setting-keys="hub.clanker_agent_roles[] hub.clanker_agent_grants[].login hub.clanker_agent_grants[].role hub.clanker_agent_grants[].max_runners"></span>
          <div class="config-help clanker-help">Empty is the safe default: nothing is permitted. Ticking a role makes it available, not granted. The note by each role names its work lane; a lane is a named path work moves along. The governor is the policy engine; its cadence says how often a role's turn is due. Agents not marked as ClankeR-run in the left menu run in the hive.</div>
          <div class="clanker-settings" id="hub-clanker-agent-roles">
            ${clankerAvailable.length === 0 ? '<span class="fs-xs text-muted">No selectable agent roles are configured.</span>' : clankerAvailable.map(function(r) {
              const checked = clankerRoles.includes(String(r).toLowerCase());
              const lane = clankerLanes[r] || {};
              const laneLabel = lane.lane === 'review_queue' ? 'review queue'
                : lane.lane === 'ci_queue' ? 'CI queue (red and unstable pull requests)'
                : lane.lane === 'adjudication_queue' ? 'adjudication queue (escalated hive pull requests; lifting needs-human is the separate switch below)'
                : lane.lane === 'cadence' ? 'cadence lane (due turns; a worker claims one when the governor\'s cadence allows it)'
                : lane.lane === 'issue_lane' ? 'issue lane' : '';
              const hasLane = laneLabel !== '';
              const note = hasLane
                ? ('work lane: ' + laneLabel + ' (still needs a grant)')
                : ('no work lane - ' + esc(String(lane.reason || 'a ClankeR holding this role would sit idle')));
              return '<label class="clanker-role-option' + (hasLane ? '' : ' clanker-role-nolane') + '"><input type="checkbox" data-ux-tier="advanced" ' + (checked ? 'checked ' : '') + 'data-change-action="toggleClankerAgentRole" data-arg0="' + esc(r) + '" data-arg-types="s,c"> ' + esc(r) + ' <span class="clanker-role-note">' + note + '</span></label>';
            }).join('')}
            ${clankerUnlisted.map(function(r) {
              const orphan = clankerOrphanRoles.indexOf(r) !== -1;
              const note = orphan
                ? 'agent no longer configured - admits nobody; untick to remove it and its grants'
                : 'external role with no resident agent (still needs a grant)';
              return '<label class="clanker-role-option clanker-role-nolane' + (orphan ? ' clanker-role-orphan' : '') + '"' + (orphan ? ' data-clanker-orphan-role="' + esc(r) + '"' : '') + '><input type="checkbox" data-ux-tier="advanced" checked data-change-action="toggleClankerAgentRole" data-arg0="' + esc(r) + '" data-arg-types="s,c"> ' + esc(r) + ' <span class="clanker-role-note">' + note + '</span></label>';
            }).join('')}
            ${clankerNeverNames.length === 0 ? '' : '<div class="config-help clanker-help" id="hub-clanker-never-runnable">Never runnable by a ClankeR, whatever is ticked: ' + clankerNeverNames.map(function(r) { return esc(r) + ' (' + esc(String(clankerNever[r] || '')) + ')'; }).join('; ') + '. Every other role follows the agents this hive has configured.</div>'}
          </div>
        </div>

        <div class="config-toggle">
          <div class="config-toggle-switch ${hub.clanker_adjudicator_lifts_needs_human ? 'on' : ''}" data-ux-tier="advanced" data-action="toggleConfigSwitch" data-section="hub" data-key="clanker_adjudicator_lifts_needs_human"></div>
          <span class="config-toggle-label">ClankeR adjudicator may lift needs-human ${settingHelpMark('contributor-relay', 'clanker-run-hive-agents', 'ClankeR adjudicator may lift needs-human', `Off by default, and separate from the adjudicator role tick and its grant. The adjudicator is the agent role that rules on escalated hive pull requests. Off: a ClankeR adjudicator's REPAIR or DE-ESCALATE verdict is recorded and handed to a maintainer. A needs-human then stays until a trusted merger replies /hive approve. On: the hive lifts a needs-human it applied itself once the verdict is delivered. The pull request can then merge on green with no person involved. A needs-human a person applied is never lifted by a ClankeR verdict.`)}</span>
          <span hidden data-setting-keys="hub.clanker_adjudicator_lifts_needs_human"></span>
        </div>

        <div class="config-field">
          <label>ClankeR-run grants ${settingHelpMark('contributor-relay', 'clanker-run-hive-agents', 'ClankeR-run grants', `An explicit permission for one contributor identity (GitHub login) to run one hive agent role in their ClankeR. Each grant is one identity and one role. A grant for scanner does not admit reviewer, and one contributor's grant says nothing about another. With no grant nobody may run any role, whatever the role list above says. A grant is necessary but not sufficient. The identity must also meet the role's own trust floor. That floor is contributor for scanner, quality and outreach. It is trusted for reviewer and the privileged roles. Removing a grant or a role closes the affected live ClankeR connections at once. The check also re-runs on every heartbeat, without a restart.`)}</label>
          ${clankerGrants.length === 0
            ? '<div class="config-help clanker-help">No grants. No contributor may run a hive agent in a ClankeR. This is the default.</div>'
            : '<div class="clanker-grants">' + clankerGrants.map(function(g) {
                const login = esc(String((g && g.login) || ''));
                const role = esc(String((g && g.role) || ''));
                const cap = Math.max(0, Math.floor(Number((g && g.max_runners) || 0)));
                const running = clankerRunning(login, role);
                return '<span class="clanker-grant-chip">' + login + ' <span class="clanker-grant-as">as</span> ' + role +
                  ' <span class="clanker-grant-running">running ' + running + '</span>' +
                  ' <label class="clanker-grant-cap-label">max <input class="clanker-grant-cap" type="number" min="0" step="1" value="' + (cap > 0 ? cap : '') + '" placeholder="no cap" data-ux-tier="advanced" data-change-action="setClankerAgentGrantMaxRunners" data-arg0="' + login + '" data-arg1="' + role + '" data-arg-types="s,s,N" aria-label="Maximum runners for ' + login + ' as ' + role + '"></label>' +
                  ' <span class="clanker-grant-remove" data-ux-tier="advanced" data-action="removeClankerAgentGrant" data-arg0="' + login + '" data-arg1="' + role + '" role="button" tabindex="0" aria-label="Remove grant for ' + login + ' as ' + role + '">✕</span></span>';
              }).join('') + '</div>'}
          ${clankerRoles.length === 0
            ? '<div class="config-help clanker-help">Tick at least one role above before adding a grant. A grant for a role that is not permitted could never take effect.</div>'
            : '<div class="clanker-grant-form"><input class="clanker-grant-login" type="text" id="hub-clanker-grant-login" placeholder="GitHub login" aria-label="Contributor GitHub login for the grant"><select id="hub-clanker-grant-role" aria-label="Role for the grant">' + clankerRoles.map(function(r) { return '<option value="' + esc(r) + '">' + esc(r) + '</option>'; }).join('') + '</select><input class="clanker-grant-cap" type="number" min="0" step="1" id="hub-clanker-grant-max" placeholder="max runners" aria-label="Maximum concurrent runners for this grant; blank means no cap"><button class="hv-btn btn-secondary btn-sm" data-ux-tier="advanced" data-action="addClankerAgentGrant">Add grant</button></div>'}
        </div>

        <div class="config-field">
          <label>Help &amp; community links ${settingHelpMark('contributor-relay', '', 'Help & community links', `Shown on /contribute Onboarding, Operations, and in relay terminals at connect. One "Label | URL" per line, max 5. Discord channel URLs only work for existing server members; prefer https://hivecommons.dev/discord for new contributors.`)}</label>
          <textarea rows="4" style="width:100%;font-family:var(--font-mono);font-size:0.72rem;resize:vertical" placeholder="Chat with other contributors | https://hivecommons.dev/discord" data-change-action="setContributeHelpLinksFromText" data-arg-types="v">${esc(helpLinksText)}</textarea>
          <span style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-2);display:block">Stored as <code>contribute.help_links[].label</code> and <code>contribute.help_links[].url</code>. Empty restores Hive's default contributor docs, issue tracker, and Twitch live stream links.</span>
        </div>

        ${renderFilterWithMode({
          label: 'Titles', noun: 'title', unit: 'issue',
          modeKey: 'contribute_titles_mode', listKey: 'contribute_deny_titles',
          mode: titlesMode, list: denyTitles, inputId: 'hub-deny-title-input',
          placeholder: 'e.g. *dashboard*, epic:*, /renovate/i'
        })}

        ${renderFilterWithMode({
          label: 'Authors', noun: 'author', unit: 'issue',
          modeKey: 'contribute_authors_mode', listKey: 'contribute_deny_authors',
          mode: authorsMode, list: denyAuthors, inputId: 'hub-deny-author-input',
          placeholder: 'e.g. renovate[bot], dependabot*'
        })}

        <hr style="border-color:var(--border);margin:var(--sp-6) var(--sp-0)">
        <h4 style="font-size:0.8rem;color:var(--muted);margin:var(--sp-0) var(--sp-0) var(--sp-4)">Model Filter ${allowModels.length === 0 ? '<span style="font-weight:400;color:var(--green);margin-left:var(--sp-4)">All models accepted</span>' : '<span style="font-weight:400;color:var(--blue);margin-left:var(--sp-4)">' + allowModels.length + ' pattern' + (allowModels.length > 1 ? 's' : '') + '</span>'}</h4>

        <div class="config-toggle">
          <div class="config-toggle-switch ${rejectUnknownModels ? 'on' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="contribute_reject_unknown_models" style="${rejectUnknownModels ? 'background:var(--red)' : ''}"></div>
          <span class="config-toggle-label" style="${rejectUnknownModels ? 'color:var(--red);font-weight:600' : ''}">Reject Unknown Models ${settingHelpMark('contributor-relay', '', 'Reject Unknown Models', `When enabled and the allowlist is non-empty, contributors using models not in the list are rejected at connect time.`)}</span>
        </div>

        <div class="config-field">
          <label>Allowed Models ${settingHelpMark('contributor-relay', '', 'Allowed Models', `Models matching these patterns are accepted. Supports wildcards (*) and regex (/pattern/). Empty = allow all.`)}</label>
          <div id="hub-allow-models" style="display:flex;flex-wrap:wrap;gap:var(--sp-2);margin-bottom:var(--sp-2)">${allowModels.map(function(m) { return '<span style="display:inline-flex;align-items:center;gap:var(--sp-2);padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);font-size:0.72rem;background:rgba(34,197,94,0.15);color:var(--green);border:1px solid rgba(34,197,94,0.3)">' + esc(m) + ' <span data-action="removeHubFilter" data-arg0="contribute_allow_models" data-arg1="' + esc(m) + '" style="cursor:pointer;opacity:0.7">✕</span></span>';}).join('')}</div>
          <div style="display:flex;flex-wrap:wrap;align-items:center;gap:var(--sp-2);margin-bottom:var(--sp-3)">
            <span class="fs-xs text-muted">Add preset:</span>
            <button class="hv-btn btn-secondary btn-sm" data-action="addModelPreset" data-arg0="claude-opus*" title="Add claude-opus* (also matches provider-prefixed names such as anthropic/claude-opus-…)">+ opus</button>
            <button class="hv-btn btn-secondary btn-sm" data-action="addModelPreset" data-arg0="claude-sonnet*" title="Add claude-sonnet*">+ sonnet</button>
            <button class="hv-btn btn-secondary btn-sm" data-action="addModelPreset" data-arg0="gpt-*" title="Add gpt-* (any GPT model)">+ gpt</button>
            <button class="hv-btn btn-secondary btn-sm" data-action="addModelPreset" data-arg0="gemini*" title="Add gemini*">+ gemini</button>
            <button class="hv-btn btn-secondary btn-sm" data-action="addModelPreset" data-arg0="deepseek*" title="Add deepseek*">+ deepseek</button>
          </div>
          <div style="display:flex;gap:var(--sp-2)"><input type="text" id="hub-allow-model-input" placeholder="e.g. claude-opus*, /gemini-\\d/" style="flex:1" data-keydown-action="addHubFilter" data-arg0="contribute_allow_models" data-arg1="hub-allow-model-input" data-prevent="1" data-keys="Enter"><button class="hv-btn btn-primary btn-sm" data-action="addHubFilter" data-arg0="contribute_allow_models" data-arg1="hub-allow-model-input">Add</button></div>
        </div>

        <div class="config-field">
          <label for="hub-model-preference">Model preference ${yamlHint('hub.contribute_model_preference[]')} ${settingHelpMark('contributor-relay', '', 'Model preference', `Which contributors are offered tasks and rework first, by model. One group per line, the most preferred first; separate the patterns in a group with spaces. Same patterns as Allowed Models. Accepted models in no group come last and still get work. Empty = no preference.`)}</label>
          <textarea id="hub-model-preference" rows="3" placeholder="claude-opus-5* claude-fable-5*\nclaude-sonnet-5* gpt-6*-sol*" data-change-action="setContributeModelPreferenceFromText" data-arg-types="v">${esc(modelPreferenceText)}</textarea>
          <div class="config-hint">An item waits at most the round-robin turn bound for an idle preferred worker. The bound is 90 seconds by default. Then anyone may take it.</div>
          <button class="hv-btn btn-secondary btn-sm" data-ux-tier="advanced" data-action="loadModelPreferenceActivity">Show who got work</button>
          <div id="hub-model-preference-activity" class="config-hint" aria-live="polite"></div>
        </div>

        <div class="config-field">
          <label for="hub-accepted-model-names">Accepted models shown to contributors ${yamlHint('hub.contribute_accepted_model_names[]')} ${settingHelpMark('contributor-relay', '', 'Accepted models shown to contributors', `Readable model names, one per line (for example Claude Opus 5). They are shown on the contributor page and in the relay's rejection message while the allowlist is enforced. Display only: admission still follows the patterns above. If empty, the patterns are listed instead. Regular expressions are spelled out as names where possible, and never shown as written.`)}</label>
          <textarea id="hub-accepted-model-names" data-ux-tier="advanced" rows="3" placeholder="Claude Opus 5\nClaude Sonnet 5" data-change-action="setContributeAcceptedModelNamesFromText" data-arg-types="v">${esc(acceptedModelNamesText)}</textarea>
          ${modelNamesWarning ? '<div class="config-hint config-hint-warn" role="alert">' + esc(modelNamesWarning) + '</div>' : ''}
          ${(modelNamesUnmatched.length || modelPatternsUncovered.length) ? '<div class="config-hint" role="alert" style="color:var(--yellow);font-size:var(--fs-sm);margin-top:var(--sp-2)">The names and the patterns have drifted apart' + (modelNamesUnmatched.length ? '; no pattern admits: ' + modelNamesUnmatched.map(esc).join(', ') : '') + (modelPatternsUncovered.length ? '; no name shown for: ' + modelPatternsUncovered.map(esc).join(', ') : '') + '. Contributors see the names, but admission follows the patterns.</div>' : ''}
        </div>

        <div class="config-field">
          <label for="hub-model-request-url">Model request link ${settingHelpMark('contributor-relay', '', 'Model request link', `Where the "Want to use a different model? Put in a request with a maintainer." line points. Empty = a new issue on the hive's primary repository.`)}</label>
          <input type="text" id="hub-model-request-url" data-ux-tier="advanced" value="${esc(modelRequestURL)}" placeholder="https://github.com/owner/repo/issues/new" data-change-action="markDirty" data-arg0="hub" data-arg1="contribute_model_request_url" data-arg-types="s,s,v">
        </div>

        <div class="config-field">
          <label for="hub-min-reasoning-effort">Effort floor ${settingHelpMark('contributor-relay', '', 'Effort floor', `Minimum reasoning effort a contributor relay must run at, compared per backend on minimal &lt; low &lt; medium &lt; high &lt; xhigh &lt; max. A floor above a backend's highest level is met by that backend's highest level. Relays below the floor are rejected at connect time. None = no floor.`)}</label>
          <select id="hub-min-reasoning-effort" data-change-action="markDirty" data-arg0="hub" data-arg1="contribute_min_reasoning_effort" data-arg-types="s,s,v">
            <option value=""${minEffort ? '' : ' selected'}>none</option>
            ${effortFloorOptions.map(function(e) { return '<option value="' + esc(e) + '"' + (e === minEffort ? ' selected' : '') + '>' + esc(e) + '</option>'; }).join('')}
          </select>
        </div>

        <div class="config-toggle">
          <div class="config-toggle-switch ${rejectUnknownEffort ? 'on danger' : ''}" data-action="toggleConfigSwitch" data-section="hub" data-key="contribute_reject_unknown_effort"></div>
          <span class="config-toggle-label ${rejectUnknownEffort ? 'danger' : ''}">Reject Unknown Effort ${settingHelpMark('contributor-relay', '', 'Reject Unknown Effort', `When enabled and an effort floor is set, a contributor whose effort is empty is rejected at connect time. So is one whose backend does not recognise the effort. When off, they are admitted.`)}</span>
        </div>

        <div class="config-field">
          <label>Per-contributor exceptions <span class="hub-exc-label-badge">testing</span> ${settingHelpMark('contributor-relay', '', 'Per-contributor exceptions', `One contributor may run a model the Model Filter above refuses, or a lower effort floor, for a limited time. The hive collects results while it lasts. The hive-wide filter runs first. An exception is checked only when that filter would refuse. It admits only the models it lists. It is ignored once it expires or the contributor is revoked. It widens model and effort admission only. Trust tier, rate limits, review and merge rules are unchanged. Exceptions are never part of the public fleet response.`)}</label>
          <div id="hub-model-exceptions"><span class="fs-xs text-muted">Loading…</span></div>
        </div>

        <hr class="config-section-rule">

        ${renderFilterWithMode({
          label: 'Labels', noun: 'label', unit: 'issue', perLabel: true,
          modeKey: 'contribute_labels_mode', listKey: 'contribute_deny_labels',
          mode: labelsMode, list: denyLabels, inputId: 'hub-deny-label-input',
          placeholder: 'e.g. good-first-issue, help-wanted'
        })}

        <div class="config-field">
          <label>Repos for Contribute ${settingHelpMark('contributor-relay', '', 'Repos for Contribute', `Toggle which repos serve work to contributors. New repos default to on.`)}</label>
          <div style="display:flex;flex-direction:column;gap:var(--sp-2)">${repos.map(function(r) {
            return '<div class="config-toggle" style="padding:var(--sp-1) var(--sp-0)"><div class="config-toggle-switch ' + (r.enabled ? 'on' : '') + '" data-action="toggleContribRepo" data-arg1="' + esc(r.full) + '" data-arg-types="t,s"></div><span style="font-size:0.78rem">' + esc(r.full) + '</span></div>';
          }).join('')}</div>
          <div style="font-size:0.65rem;color:var(--muted);margin-top:var(--sp-3)">Raw disabled_repos: <code>${esc(rawDisabledRepos.length ? rawDisabledRepos.join(', ') : 'none')}</code></div>
        </div>

        <div class="config-field">
          <label>Tier Access &amp; Rate Limits ${settingHelpMark('contributor-trust-and-roles', 'contributor-trust-tiers', 'Tier Access & Rate Limits', `Toggle tiers on/off and set tasks/hour, tasks/day, max concurrent per tier. 0 = unlimited.`)}</label>
          <div style="display:flex;flex-direction:column;gap:var(--sp-3)">${tiers.map(function(t) {
            const enabled = !(hub.disabled_tiers || []).includes(t);
            const defaults = {newcomer:{mph:3,mpd:10,mc:1},contributor:{mph:10,mpd:50,mc:2},trusted:{mph:30,mpd:200,mc:5},merger:{mph:30,mpd:200,mc:5},advisor:{mph:0,mpd:0,mc:0}};
            const def = defaults[t] || {mph:3,mpd:10,mc:1};
            const limits = (hub.tier_limits || {})[t] || {};
            const mph = limits.max_per_hour != null ? limits.max_per_hour : def.mph;
            const mpd = limits.max_per_day != null ? limits.max_per_day : def.mpd;
            const mc = limits.max_concurrent != null ? limits.max_concurrent : def.mc;
            return '<div style="display:flex;align-items:center;gap:var(--sp-4);padding:var(--sp-1) var(--sp-0)"><div class="config-toggle-switch ' + (enabled ? 'on' : '') + '" data-action="toggleContribTier" data-arg1="' + t + '" data-arg-types="t,s" style="flex-shrink:0"></div><span style="font-size:0.78rem;width:80px">' + t + '</span>' +
              '<input type="number" min="0" placeholder="/hr" value="' + mph + '" style="width:50px;padding:var(--sp-1) var(--sp-2);font-size:0.72rem;background:var(--bg);border:1px solid var(--border);border-radius:var(--r-sm);color:var(--text)" data-change-action="setTierLimit" data-arg0="' + t + '" data-arg1="max_per_hour" data-arg-types="s,s,N">' +
              '<input type="number" min="0" placeholder="/day" value="' + mpd + '" style="width:50px;padding:var(--sp-1) var(--sp-2);font-size:0.72rem;background:var(--bg);border:1px solid var(--border);border-radius:var(--r-sm);color:var(--text)" data-change-action="setTierLimit" data-arg0="' + t + '" data-arg1="max_per_day" data-arg-types="s,s,N">' +
              '<input type="number" min="0" placeholder="max" value="' + mc + '" style="width:50px;padding:var(--sp-1) var(--sp-2);font-size:0.72rem;background:var(--bg);border:1px solid var(--border);border-radius:var(--r-sm);color:var(--text)" data-change-action="setTierLimit" data-arg0="' + t + '" data-arg1="max_concurrent" data-arg-types="s,s,N">' +
              '<span style="font-size:0.65rem;color:var(--muted)">/hr · /day · max</span></div>';
          }).join('')}</div>
        </div>
        ${renderHubSettingsParity(hub)}`;
    }

    // ---- Settings → Hub → hub settings ----
    // The scalar hub.* keys, saved with the rest of the Hub tab through
    // PUT /api/config/governor/hub (owner-only; 0 or empty restores the
    // default). cluster_id and hive_type are identity keys written by hub
    // provisioning, and the two deprecated already-done aliases are no longer
    // edited, so those are display-only. The hub-only secrets are write-only:
    // only whether one is set is ever shown.
    function renderHubSettingsParity(hub) {
      const st = hub.settings || {};
      const def = st.defaults || {};
      const ann = st.contribute_announcement_config || {};
      const owner = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const dis = owner ? '' : 'disabled';
      const restart = ' Requires restart.';
      const live = ' Applies without a restart.';
      const mark = (label, tip) => settingHelpMark('settings', 'hub', label, tip);
      const managedNote = st.hub_managed
        ? 'managed by the hub — change it from the hub dashboard'
        : 'set in hive.yaml; requires restart';
      const roRow = (label, path, valueHtml, note) => `<div class="config-field"><label>${esc(label)} ${yamlHint(path)}</label><div class="fs-sm break-all">${valueHtml} <span class="text-muted">— ${esc(note)}</span></div></div>`;
      const shown = v => (v !== undefined && v !== null && v !== '') ? '<code>' + esc(String(v)) + '</code>' : '<span class="text-muted">unset</span>';
      const num = (key, label, path, value, placeholder, min, max, help, tip) => `
          <div class="config-field">
            <label for="hub-set-${key}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <input id="hub-set-${key}" type="number" ${min !== '' ? `min="${min}"` : ''} max="${max}" step="1" value="${value ? esc(String(value)) : ''}" placeholder="${esc(String(placeholder))}" data-change-action="markDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,N" ${dis}>
            <div class="config-help">${help}</div>
          </div>`;
      const text = (key, label, path, value, placeholder, help, tip) => `
          <div class="config-field">
            <label for="hub-set-${key}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <input id="hub-set-${key}" type="text" value="${esc(value || '')}" placeholder="${esc(placeholder)}" data-change-action="markDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,w" ${dis}>
            <div class="config-help">${help}</div>
          </div>`;
      const toggle = (key, label, path, on, help, tip) => `
          <div class="config-toggle mt-3">
            <div id="hub-set-${key}" class="config-toggle-switch ${on ? 'on' : ''} ${owner ? '' : 'disabled'}" data-action="toggleConfigSwitch" data-section="hub" data-key="${key}" role="switch" aria-checked="${on ? 'true' : 'false'}"></div>
            <span class="config-toggle-label">${esc(label)} ${yamlHint(path)} ${mark(label, tip)} <span class="text-muted">— ${help}</span></span>
          </div>`;
      const select = (key, label, path, value, options, help, tip) => `
          <div class="config-field">
            <label for="hub-set-${key}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <select id="hub-set-${key}" data-ux-tier="advanced" data-change-action="markDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,v" ${dis}>
              ${options.map(o => `<option value="${esc(o)}" ${o === value ? 'selected' : ''}>${esc(o)}</option>`).join('')}
            </select>
            <div class="config-help">${help}</div>
          </div>`;
      const secret = (key, label, path, isSet, help, tip) => `
          <div class="config-field">
            <label for="hub-set-${key}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)} <span class="text-muted">${isSet ? 'set (hidden)' : 'not set'}</span></label>
            <input id="hub-set-${key}" type="password" autocomplete="new-password" placeholder="${esc(isSet ? 'Configured — enter a new value to change, or save an empty value to clear.' : 'not set')}" data-change-action="markDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,v" ${dis}>
            <div class="config-help">${help}</div>
          </div>`;
      const list = (key, label, path, values, placeholder, help, tip) => `
          <div class="config-field">
            <label for="hub-set-${key}">${esc(label)} ${yamlHint(path)} ${mark(label, tip)}</label>
            <input id="hub-set-${key}" type="text" data-ux-tier="advanced" value="${esc((values || []).join(', '))}" placeholder="${esc(placeholder)}" data-change-action="markCSVDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,w" ${dis}>
            <div class="config-help">${help}</div>
          </div>`;
      return `
        <hr class="config-section-rule">
        <h4 class="settings-subsection-title">Hub settings</h4>
        <div class="card-inset mt-3">
          <div class="settings-subsection-title">Hub identity</div>
          ${roRow('Cluster ID', 'hub.cluster_id', shown(st.cluster_id), managedNote)}
          ${roRow('Hive type', 'hub.hive_type', shown(st.hive_type), managedNote)}
          <div class="config-help">Written by hub provisioning; a hive type of <code>hosted</code> turns the NPS prompt on by default.</div>
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Contributor queue</div>
          ${toggle('contribute_require_explicit_accept', 'Require explicit task acceptance', 'hub.contribute_require_explicit_accept', st.contribute_require_explicit_accept, 'off by default (trusted auto-accept).' + live, 'Off (default): a task that passed admission is auto-accepted when assigned. The scoped GitHub credential is delivered right after. On: the hub withholds the credential until the contributor sends task_accepted. A task never accepted never receives a credential.')}
          <div class="config-field-row">
            ${text('contribute_already_done_label', 'Already-done label', 'hub.contribute_already_done_label', st.contribute_already_done_label, 'Default (' + (def.contribute_already_done_label || 'hive/already-done') + ')', 'Applied to issues a contributor found already resolved. Empty restores the default.' + live, 'Applied to issues a contributor found already resolved. The label is also in the default contribute skip label set. Labelled issues then stay out of the offer queue until a maintainer removes it. Empty restores the default (hive/already-done).')}
            ${num('contribute_already_done_hold_days', 'Already-done hold (days)', 'hub.contribute_already_done_hold_days', st.contribute_already_done_hold_days, def.contribute_already_done_hold_days || 30, 0, 365, 'Offer suppression after an "already done" verdict, 1–365. 0 restores the default.' + live, 'The longer offer suppression for an already-done verdict. It applies while the label/comment path is pending, or when cited evidence cannot be verified. Separate from the task cooldown. 0 restores the default (30).')}
            ${num('contribute_wall_retention_days', 'Contributor wall retention (days)', 'hub.contribute_wall_retention_days', hub.contribute_wall_retention_days, def.contribute_wall_retention_days || 90, 0, 3650, 'Older wall posts are pruned, 0–3650. 0 restores the default.' + live, 'Bounds wall posts stored on the hub data volume next to contributor profiles. Older posts are pruned on load/write. 0 means the dashboard default (90 days).')}
          </div>
          <div class="config-field-row">
            ${select('contribute_fix_lent_push', 'Lend a push key for rework', 'hub.contribute_fix_lent_push', st.contribute_fix_lent_push || def.contribute_fix_lent_push || 'off', ['off', 'fallback', 'always'], 'Off by default. Fallback: only when no connected relay can push to the PR itself, or after it has waited an hour. Always: any relay at or above the tier below.' + live, 'Lets the hub give a PR\'s rework to a relay whose contributor cannot push to the PR\'s branch. That one task is lent a short-lived push key, for the PR\'s repository only. The key is revoked when the task ends. A PR from a fork is lent only when its author allows maintainer edits.')}
            ${select('contribute_fix_lent_push_min_tier', 'Lowest tier lent a push key', 'hub.contribute_fix_lent_push_min_tier', st.contribute_fix_lent_push_min_tier || def.contribute_fix_lent_push_min_tier || 'trusted', ['contributor', 'trusted', 'merger'], 'trusted by default. A newcomer is never lent a key.' + live, 'The lowest trust tier a relay needs before the hub lends it a push key. A newcomer is never lent one, whatever this says.')}
          </div>
          ${select('contribute_token_repo_scope', 'Per-task token repository scope', 'hub.contribute_token_repo_scope', st.contribute_token_repo_scope || def.contribute_token_repo_scope || 'task', ['task', 'task_and_fix_repo', 'all_managed'], 'The default is task. With task_and_fix_repo, the token also covers the issue repository when the declared fix repository differs (GitHub only; a Forgejo hive mints per-repository). With all_managed, the token covers every contribution-eligible managed repository the relay acknowledged, plus the task repository itself. Changes apply to the next assignment.' + live, 'Controls which repositories a contributor task token can access. With task, the token covers one repository and uses the declared fix repository when present. With task_and_fix_repo, a valid Fix repository declaration also grants access to the issue repository on GitHub; the Forgejo mint stays per-repository. Operators can use all_managed to temporarily grant access to every contribution-eligible managed repository; a relay that narrowed its acknowledged repository scope receives only the repositories it acknowledged, plus the task repository itself. The scope stays fixed for the life of each assignment.')}
          ${roRow('Already-done unverified hold (days)', 'hub.contribute_already_done_unverified_hold_days', shown(st.contribute_already_done_unverified_hold_days || ''), 'deprecated alias of contribute_already_done_hold_days; set in hive.yaml')}
          ${roRow('Close already-done issues', 'hub.contribute_close_already_done', shown(st.contribute_close_already_done ? 'true' : 'false'), 'deprecated compatibility key, no longer read; set in hive.yaml')}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Priority items</div>
          <div class="config-help">Which items the hive hands out first. Three things make an item a priority item. They are a star from a user whose role counts, an end-user customer's issue, or a high-priority label. It changes order only, never what a worker may take. See docs/clanker-hive-agent-roles.md.</div>
          ${toggle('priority_items_enabled', 'Hand out priority items first', 'hub.priority_items.enabled', st.priority_items_enabled !== false, 'on by default.' + live, 'Off: no item is marked as a priority item and every lane keeps its earlier order.')}
          ${toggle('priority_items_stars', 'A star makes an item a priority item', 'hub.priority_items.stars', st.priority_items_stars !== false, 'on by default.' + live, 'Only a star set by a user whose dashboard role is listed under Roles whose stars count is read.')}
          ${toggle('priority_items_end_user_issues', 'An end-user customer issue is a priority item', 'hub.priority_items.end_user_issues', st.priority_items_end_user_issues !== false, 'on by default.' + live, 'Off: such an issue keeps the place the earlier ranking gives it and is not marked.')}
          <div class="config-field-row">
            ${list('priority_items_star_roles', 'Roles whose stars count', 'hub.priority_items.star_roles[]', st.priority_items_star_roles, 'owner', 'Comma-separated dashboard roles: owner, merger, read-write, read. Empty restores the default (owner).' + live, 'A star set by a user holding one of these roles makes the item a priority item. To stop every star from counting, turn the star switch off.')}
            ${select('priority_items_min_label_priority', 'Lowest label priority that counts', 'hub.priority_items.min_label_priority', st.priority_items_min_label_priority || 'high', ['urgent', 'high', 'medium', 'low', 'off'], 'high by default. Off takes no label from the governor label priority mapping.' + live, 'A label the governor label priority mapping puts at or above this level makes an item a priority item.')}
          </div>
          <div class="config-field-row">
            ${list('priority_items_labels', 'Further high-priority labels', 'hub.priority_items.labels[]', st.priority_items_labels, 'priority/high', 'Comma-separated labels. Empty restores the default (priority/high). The hold label is refused.' + live, 'Labels that make an item a priority item in addition to the mapped ones. An explicit empty list can only be written in hive.yaml.')}
            <div class="config-field">
              <label for="hub-set-priority_items_ordinary_after">Priority items before one ordinary item ${yamlHint('hub.priority_items.ordinary_after')} ${mark('Priority items before one ordinary item', 'The starvation guard: after this many priority items in a row, one ordinary item is offered. Zero offers every priority item first.')}</label>
              <input id="hub-set-priority_items_ordinary_after" type="number" data-ux-tier="advanced" min="0" max="1000" step="1" value="${esc(String(typeof st.priority_items_ordinary_after === 'number' ? st.priority_items_ordinary_after : 3))}" data-change-action="markDirty" data-arg0="hub" data-arg1="priority_items_ordinary_after" data-arg-types="s,s,V" ${dis}>
              <div class="config-help">0 to 1000, 3 by default. An emptied box changes nothing.${live}</div>
            </div>
          </div>
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Head-to-head evaluation</div>
          <div class="config-help">Opt-in evaluation mode (hivecommons/hive#22316). Opted-in relays run sandboxed same-issue tasks when no real work is assignable. Results are compared head-to-head and never mixed into production stats. Contributors opt in per relay with HIVE_EVAL_OPT_IN=1. See docs/contribute-eval.md.</div>
          ${toggle('contribute_eval_enabled', 'Enable eval task dispatch', 'hub.contribute_eval_enabled', st.contribute_eval_enabled, 'off by default; nothing is dispatched until this is on AND a relay opts in.' + live, 'Lets the hub hand opted-in contributor relays sandboxed evaluation tasks when no real work is assignable. Each task is the same issue, on a pinned base commit, with no push, PR or comment. Eval results go to a separate log and never enter the production effective-models score.')}
          <div class="config-field-row">
            ${text('eval_judge_model', 'Judge model', 'hub.eval_judge_model', st.eval_judge_model, 'empty = judge disabled', 'The hub-side model for the optional blinded pairwise judge. Empty keeps the judge fully off. HIVE_EVAL_JUDGE_MODEL overrides it; HIVE_EVAL_JUDGE_ENDPOINT must also be set for calls to run.' + live, 'The blinded LLM-judge compares eval diffs pairwise. It is shown as a separate judge score, never merged into the automated rating. Runs on the hub\'s own configured model, never a contributor account.')}
            ${num('eval_judge_max_per_day', 'Judge daily pair cap', 'hub.eval_judge_max_per_day', st.eval_judge_max_per_day, 0, 0, 1000, 'Judge comparisons per UTC day, 0-1000. 0 disables the judge even when a model is set.' + live, 'Caps hub-side judge spend per day. Enabling the judge always takes an explicit positive cap here.')}
          </div>
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Contributor announcement</div>
          <div class="config-field">
            <label for="hub-set-ann-text">Text ${yamlHint('hub.contribute_announcement.text')} ${mark('Announcement text', 'Operator notice for contributors, shown on /contribute Operations/Profile, above the Onboarding command block, and in connected relay terminals. Server-sanitised plain text capped at 500 characters; empty clears the announcement.')}</label>
            <textarea id="hub-set-ann-text" rows="2" maxlength="500" data-change-action="hubAnnouncementChanged" ${dis}>${esc(ann.text || '')}</textarea>
            <div class="config-help">Empty clears the announcement.${live}</div>
          </div>
          <div class="config-field-row">
            <div class="config-field">
              <label for="hub-set-ann-level">Level ${yamlHint('hub.contribute_announcement.level')} ${mark('Announcement level', 'info or warning.')}</label>
              <select id="hub-set-ann-level" data-change-action="hubAnnouncementChanged" ${dis}>
                ${['info', 'warning'].map(v => `<option value="${v}" ${(ann.level || 'info') === v ? 'selected' : ''}>${v}</option>`).join('')}
              </select>
            </div>
            <div class="config-field">
              <label for="hub-set-ann-expires">Expires at ${yamlHint('hub.contribute_announcement.expires_at')} ${mark('Announcement expiry', 'Optional RFC3339 time after which the announcement is no longer shown, e.g. 2026-12-31T18:00:00Z. Empty never expires.')}</label>
              <input id="hub-set-ann-expires" type="text" value="${esc(ann.expires_at || '')}" placeholder="2026-12-31T18:00:00Z" data-change-action="hubAnnouncementChanged" ${dis}>
            </div>
          </div>
          ${roRow('Announcement ID', 'hub.contribute_announcement.id', shown(ann.id), 'minted by the dashboard whenever the text changes, so dismissed banners reappear')}
          ${roRow('Announcement author', 'hub.contribute_announcement.set_by', shown(ann.set_by), 'managed by the hive; do not edit by hand. Records the GitHub login of the person who last changed the text.')}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Snapshots, upgrades and telemetry</div>
          <div class="config-field-row">
            ${num('snapshot_interval_min', 'Snapshot interval (minutes)', 'hub.snapshot_interval_min', hub.snapshot_interval_min, def.snapshot_interval_min || 15, 0, 1440, 'How stale /snapshot may get before it is rebuilt, 5–1440. 0 restores the default.' + live, 'The public /snapshot page is rebuilt when it is older than this. Values below 5 use the default (15 minutes).')}
            ${num('upgrade_drain_timeout_s', 'Upgrade drain timeout (seconds)', 'hub.upgrade_drain_timeout_s', st.upgrade_drain_timeout_s, def.upgrade_drain_timeout_s || 2700, '', 86400, 'Self-upgrade waits up to this long for in-flight agent kicks. 0 restores the default; negative disables draining.' + restart, 'A hub-instructed self-upgrade waits up to this long for in-flight agent kicks to finish, then exits anyway. A kick is one work turn handed to an agent. New kicks are withheld while it waits. 0/unset = 45 min; a negative value disables draining.')}
          </div>
          ${toggle('task_status_push', 'Push task status to the hub', 'hub.task_status_push', st.task_status_push, 'on by default; HIVE_HUB_TASK_STATUS_PUSH overrides.' + restart, 'Controls the separate task-status push loop, not the core heartbeat or hub-managed upgrade/config delivery. Off stops only the task-status loop.')}
          ${toggle('nps_enabled', 'NPS feedback prompt', 'hub.nps_enabled', st.nps_enabled, 'on by default for hosted spokes, off otherwise; HIVE_NPS_ENABLED overrides.' + live, 'Enables the dashboard NPS feedback prompt. Responses go to the hub over the spoke\'s authenticated hub link, without the user\'s identity. They are visible only to hub admins. A hive with no hub link sends nothing unless a relay is configured.')}
        </div>
        <div class="card-inset mt-5">
          <div class="settings-subsection-title">Hub-only secrets</div>
          <div class="config-help">Used only when this hive runs as a hub. Values are write-only and never shown.</div>
          ${secret('notifications_discord_requests_webhook_url', 'Provision request Discord webhook', 'hub.notifications.discord.requests_webhook_url', st.notifications_discord_requests_webhook_set, 'Posts new hosted-hive provision requests to Discord. Must be https. Read by the hub on each request.', 'Discord webhook the hub posts new hosted-hive provision requests to. Wins over notifications.discord.requests_webhook_url. Must start with https:// and not target a private address.')}
          ${secret('nps_relay_pull_secret', 'NPS relay pull secret', 'hub.nps_relay_pull_secret', st.nps_relay_pull_secret_set, 'The credential the hub uses to pull and ack NPS relay entries. HIVE_NPS_RELAY_PULL_SECRET overrides it; prefer the env var.', 'Secret, hub only. The credential the hub uses to pull and ack relay entries. Prefer the HIVE_NPS_RELAY_PULL_SECRET env var.')}
          ${owner ? '' : '<div class="config-help mt-3">Owner role required to change these settings.</div>'}
        </div>`;
    }

    // The announcement is saved as one object; any field edit sends all three.
    function hubAnnouncementChanged() {
      const v = id => ((document.getElementById(id) || {}).value || '').trim();
      markDirty('hub', 'contribute_announcement', {
        text: v('hub-set-ann-text'),
        level: v('hub-set-ann-level') || 'info',
        expires_at: v('hub-set-ann-expires')
      });
    }

    // HEARTBEAT_OMIT_CLASSES mirrors config.HeartbeatOmitAll; tradeoffs match docs/telemetry.md.
    var HEARTBEAT_OMIT_CLASSES = [
      ['repos', 'Repo names', 'Hub cannot list this hive\'s repos or per-repo activity.'],
      ['users', 'Usernames', 'Hub loses owner, leaderboard and per-user time-in-hive.'],
      ['task_titles', 'Task titles', 'Hub leaderboard shows no current task.'],
      ['dashboard_urls', 'Dashboard URLs', 'Hub cannot link to this hive\'s dashboard or snapshot.']
    ];
    function renderHubTelemetryOmit(omitted) {
      var set = {};
      (omitted || []).forEach(function(c) { set[c] = true; });
      return '<div style="display:flex;flex-direction:column;gap:var(--sp-2)">' + HEARTBEAT_OMIT_CLASSES.map(function(c) {
        var off = !!set[c[0]];
        return '<div style="font-size:var(--fs-sm);color:var(--text)"><span style="display:inline-block;min-width:7.5rem">' + esc(c[1]) + '</span>' +
          '<span style="font-weight:600;color:' + (off ? 'var(--green)' : 'var(--muted)') + '">' + (off ? 'Withheld' : 'Sent') + '</span>' +
          '<span style="color:var(--muted)"> — ' + esc(c[2]) + '</span></div>';
      }).join('') + '</div>';
    }

    // Auto-update section helpers (#6962, #6963). autoUpdatePeriodLabel maps
    // the stored auto_upgrade_mode onto a human label; an absent/unknown mode
    // is shown as "Unknown", never guessed. fetchAutoUpdateStatus renders the
    // live status from /api/version's autoUpdate object — the single source of
    // truth built server-side — and NEVER paints a non-healthy state green.
    function autoUpdatePeriodLabel(mode) {
      switch (String(mode || '').toLowerCase()) {
        case 'instant': return 'Instant — as soon as a new version is available';
        case 'daily': return 'Daily';
        case 'weekly': return 'Weekly';
        case 'interval': return 'Interval — at most one upgrade per minimum period, whatever the clock says';
        default: return 'Unknown — not yet reported by the hub';
      }
    }

    // Pure: the hub's relayed minimum between automatic upgrades in short
    // words (au.cooldownSeconds, #28744), "" when the hub has not sent one.
    function autoUpgradeMinimumWords(seconds) {
      var h = Math.round(Number(seconds) / 3600);
      if (!h || h < 1) return '';
      return h < 48 ? h + ' h' : Math.round(h / 24) + ' d';
    }

    // Reflect the hub's upgrade policy (#7262) onto the Hub tab controls. The
    // spoke-local hub.auto_upgrade toggle is only the policy when the hub says
    // the spoke manages its own upgrades (or nobody does); on a hub-managed
    // hive the hub owns it, so lock the switch and label who owns it.
    function applyAutoUpdatePolicyToHubTab(au) {
      var sw = document.getElementById('hub-autoupdate-toggle');
      var who = document.getElementById('hub-autoupdate-managed-by');
      var sched = document.getElementById('hub-autoupdate-schedule');
      if (!au || au.policySource !== 'hub') return;
      if (sw) {
        sw.classList.toggle('on', !!au.enabled);
        var hubOwned = au.managedBy === 'hub';
        sw.style.pointerEvents = hubOwned ? 'none' : '';
        sw.style.opacity = hubOwned ? '0.55' : '';
        sw.title = hubOwned ? 'Managed by the hub — change it from the hub dashboard' : '';
      }
      if (who) {
        var label = au.managedBy === 'hub' ? 'managed by the hub'
          : au.managedBy === 'spoke' ? 'self-managed on hub instruction'
          : 'not managed';
        if (au.paused) label += ', paused fleet-wide';
        who.textContent = '(' + label + ') ';
        who.style.color = 'var(--muted)';
      }
      if (sched) {
        var label = autoUpdatePeriodLabel(au.period);
        var minimum = autoUpgradeMinimumWords(au.cooldownSeconds);
        if (au.period === 'interval' && minimum) {
          label = 'Interval — at most one upgrade every ' + minimum + ', whatever the clock says';
        }
        if (au.nextEligibleAt) label += ' — next eligible at ' + au.nextEligibleAt;
        sched.textContent = label + (au.paused ? ' — paused fleet-wide by a hub admin' : '');
      }
    }

    function fetchAutoUpdateStatus() {
      fetch('/api/version').then(function(r) { return r.json(); }).then(function(v) {
        var el = document.getElementById('hub-autoupdate-status');
        if (!el) return;
        var au = v && v.autoUpdate;
        if (!au) {
          // Older server without the field: be explicit rather than silent.
          el.style.color = 'var(--muted)';
          el.textContent = 'Auto-update status unavailable from this hive.';
          return;
        }
        // state → colour. Only up_to_date and disabled are non-alarming; every
        // other state (behind, retrying, failed, unknown) is NOT healthy and
        // must not read green — this is the #6963 guard.
        var color = 'var(--muted)', icon = 'ⓘ';
        switch (au.state) {
          case 'up_to_date': color = 'var(--green)'; icon = '✓'; break;
          case 'disabled': color = 'var(--muted)'; icon = '⊘'; break;
          case 'paused': color = 'var(--muted)'; icon = '⏸'; break;
          case 'behind': color = 'var(--yellow, #d4a017)'; icon = '⬆'; break;
          case 'retrying': color = 'var(--yellow, #d4a017)'; icon = '⟳'; break;
          case 'failed': color = 'var(--red)'; icon = '⚠'; break;
          case 'unknown': default: color = 'var(--yellow, #d4a017)'; icon = '❔'; break;
        }
        applyAutoUpdatePolicyToHubTab(au);
        var html = '<div style="color:' + color + ';font-weight:600">' + icon + ' ' + escapeHtml(au.detail || au.state || 'unknown') + '</div>';
        var rows = '';
        if (au.currentCommit) rows += '<div>Current commit: <code>' + escapeHtml(au.currentCommit) + '</code></div>';
        if (au.targetBranch || au.targetChannel) {
          var line = au.targetBranch ? '<code>' + escapeHtml(au.targetBranch) + '</code>' : '';
          if (au.targetChannel) line += (line ? ' via ' : '') + '<code>:' + escapeHtml(au.targetChannel) + '</code> channel';
          var tipWord = au.targetChannel ? 'channel at' : 'tip';
          rows += '<div>Target line: ' + line + (au.targetCommit ? ' (' + tipWord + ' <code>' + escapeHtml(au.targetCommit) + '</code>)' : '') + '</div>';
        }
        if (au.policySource === 'hub') rows += '<div>Policy source: the hub (heartbeat)</div>';
        else rows += '<div>Policy source: this spoke\'s local config (the hub has not reported a policy)</div>';
        if (au.commitsBehind != null) rows += '<div>Commits behind: ' + escapeHtml(String(au.commitsBehind)) + '</div>';
        if (au.state !== 'disabled' && au.state !== 'paused') {
          var next = au.nextUpdateAt || (au.nextUpdateStatus === 'none' ? 'none queued (stable is current)' : (au.nextUpdateStatus === 'paused' ? 'paused' : 'unknown'));
          rows += '<div>Next update: ' + escapeHtml(next) + '</div>';
        }
        if (au.heldReason) rows += '<div class="text-warn">Scheduled update held' + (au.heldAt ? ' at ' + escapeHtml(au.heldAt) : '') + ': ' + escapeHtml(au.heldReason) + '</div>';
        if (au.lastAttemptAt) rows += '<div>Last attempt: ' + escapeHtml(au.lastAttemptAt) + '</div>';
        if (au.lastError) rows += '<div class="text-danger">Last error: ' + escapeHtml(au.lastError) + '</div>';
        el.style.color = 'var(--muted)';
        el.innerHTML = html + '<div style="margin-top:var(--sp-2);line-height:1.5">' + rows + '</div>';
      }).catch(function() {
        var el = document.getElementById('hub-autoupdate-status');
        if (el) { el.style.color = 'var(--muted)'; el.textContent = 'Auto-update status unavailable (could not reach /api/version).'; }
      });
    }

    function fetchQueueCount() {
      // Use the same source as the Operations tab's Ready-work queue
      // (/api/contribute/queue). Both endpoints now describe admitted work, but
      // the queue remains this panel's source of truth because queue_total is
      // uncapped and excludes separately visible operator-held rows.
      fetch('/api/contribute/queue').then(function(r) { return r.json(); }).then(function(d) {
        var el = document.getElementById('hub-queue-count');
        if (el) el.textContent = (d.queue_total != null ? d.queue_total : (d.queue || []).length) + ' items in queue';
      }).catch(function() {
        var el = document.getElementById('hub-queue-count');
        if (el) el.textContent = '—';
      });
    }

    function toggleAutoSnapshot(el) {
      el.classList.toggle('on');
      var isOn = el.classList.contains('on');
      markDirty('hub', 'auto_snapshot', isOn);
      var urlInput = document.getElementById('hub-snapshot-url');
      if (urlInput) {
        urlInput.disabled = isOn;
        urlInput.style.opacity = isOn ? '0.5' : '1';
        urlInput.placeholder = isOn ? '' : 'https://your-site.com/dashboard-preview';
        if (isOn) {
          var dashUrl = (_configState.data.hub || {}).dashboard_url || window.location.origin || '';
          if (dashUrl) {
            var snapUrl = dashUrl.replace(/\/$/, '') + '/snapshot';
            urlInput.value = snapUrl;
            markDirty('hub', 'snapshot_url', snapUrl);
          }
        }
      }
    }

    // toggleCooldownEnabled flips the Task Cooldown switch and live-enables/disables
    // the paired period input (mirrors toggleAutoSnapshot). Marks the section dirty so
    // Save PUTs contribute_cooldown_enabled through /api/config/governor/hub.
    function toggleCooldownEnabled(el) {
      el.classList.toggle('on');
      var isOn = el.classList.contains('on');
      markDirty('hub', 'contribute_cooldown_enabled', isOn);
      var hoursInput = document.getElementById('hub-cooldown-hours');
      if (hoursInput) {
        hoursInput.disabled = !isOn;
        hoursInput.style.opacity = isOn ? '1' : '0.5';
      }
    }

    function toggleDelegatableAgentRole(role, enabled) {
      var hub = (_configState.data && _configState.data.hub) || {};
      var base = ['scanner', 'quality', 'outreach'];
      var roles = (hub.contribute_delegatable_roles || base).map(function(r) { return String(r || '').toLowerCase(); });
      base.forEach(function(r) { if (!roles.includes(r)) roles.push(r); });
      role = String(role || '').toLowerCase();
      roles = roles.filter(function(r) { return r && r !== 'supervisor' && (enabled || r !== role); });
      if (enabled && role && !roles.includes(role)) roles.push(role);
      roles.sort();
      hub.contribute_delegatable_roles = roles;
      markDirty('hub', 'contribute_delegatable_roles', roles);
    }

    // Clanker-run hive agents (Settings -> Hub -> Contributor Relay). The
    // role tick list and the grant list are two separate, empty-by-default
    // dimensions of one permission: a role must be ticked AND a matching
    // identity grant must exist. Clearing a role also drops any grant for it,
    // so the panel never shows a grant that the server would discard.
    function toggleClankerAgentRole(role, enabled) {
      var hub = (_configState.data && _configState.data.hub) || (_configState.data.hub = {});
      role = String(role || '').toLowerCase();
      var roles = (hub.clanker_agent_roles || []).map(function(r) { return String(r || '').toLowerCase(); });
      roles = roles.filter(function(r) { return r && r !== role; });
      if (enabled && role) roles.push(role);
      roles.sort();
      hub.clanker_agent_roles = roles;
      markDirty('hub', 'clanker_agent_roles', roles);
      var grants = (hub.clanker_agent_grants || []).filter(function(g) {
        return roles.indexOf(String((g && g.role) || '').toLowerCase()) !== -1;
      });
      if (grants.length !== (hub.clanker_agent_grants || []).length) {
        hub.clanker_agent_grants = grants;
        markDirty('hub', 'clanker_agent_grants', grants);
      }
      renderConfigTab('Hub');
    }

    function addClankerAgentGrant() {
      var hub = (_configState.data && _configState.data.hub) || (_configState.data.hub = {});
      var loginEl = document.getElementById('hub-clanker-grant-login');
      var roleEl = document.getElementById('hub-clanker-grant-role');
      var maxEl = document.getElementById('hub-clanker-grant-max');
      var login = String((loginEl && loginEl.value) || '').trim().toLowerCase();
      var role = String((roleEl && roleEl.value) || '').trim().toLowerCase();
      var maxRunners = Math.max(0, Math.floor(Number((maxEl && maxEl.value) || 0) || 0));
      if (!login || !role) return;
      var roles = (hub.clanker_agent_roles || []).map(function(r) { return String(r || '').toLowerCase(); });
      if (roles.indexOf(role) === -1) return;
      var grants = Array.isArray(hub.clanker_agent_grants) ? hub.clanker_agent_grants.slice() : [];
      var exists = grants.some(function(g) {
        return String((g && g.login) || '').toLowerCase() === login && String((g && g.role) || '').toLowerCase() === role;
      });
      if (!exists) {
        grants.push(maxRunners > 0 ? { login: login, role: role, max_runners: maxRunners } : { login: login, role: role });
        grants.sort(function(a, b) {
          if (a.role !== b.role) return a.role < b.role ? -1 : 1;
          return a.login < b.login ? -1 : (a.login > b.login ? 1 : 0);
        });
        hub.clanker_agent_grants = grants;
        markDirty('hub', 'clanker_agent_grants', grants);
      }
      if (loginEl) loginEl.value = '';
      if (maxEl) maxEl.value = '';
      renderConfigTab('Hub');
    }

    // setClankerAgentGrantMaxRunners saves one grant's runner cap. 0 or a
    // blank input removes the cap, which is the documented default.
    function setClankerAgentGrantMaxRunners(login, role, raw) {
      var hub = (_configState.data && _configState.data.hub) || {};
      login = String(login || '').toLowerCase();
      role = String(role || '').toLowerCase();
      var maxRunners = Math.max(0, Math.floor(Number(raw) || 0));
      var grants = Array.isArray(hub.clanker_agent_grants) ? hub.clanker_agent_grants.map(function(g) {
        if (String((g && g.login) || '').toLowerCase() !== login || String((g && g.role) || '').toLowerCase() !== role) return g;
        var next = { login: g.login, role: g.role };
        if (maxRunners > 0) next.max_runners = maxRunners;
        return next;
      }) : [];
      hub.clanker_agent_grants = grants;
      markDirty('hub', 'clanker_agent_grants', grants);
      renderConfigTab('Hub');
    }

    function removeClankerAgentGrant(login, role) {
      var hub = (_configState.data && _configState.data.hub) || {};
      login = String(login || '').toLowerCase();
      role = String(role || '').toLowerCase();
      var grants = (hub.clanker_agent_grants || []).filter(function(g) {
        return !(String((g && g.login) || '').toLowerCase() === login && String((g && g.role) || '').toLowerCase() === role);
      });
      hub.clanker_agent_grants = grants;
      markDirty('hub', 'clanker_agent_grants', grants);
      renderConfigTab('Hub');
    }

    // renderFilterWithMode renders one contribute filter as a mode toggle
    // (Allow only / Deny) plus a single list of patterns — the well-known
    // allowlist/denylist pattern. cfg: {label, noun, unit, modeKey, listKey,
    // mode, list, inputId, placeholder, perLabel}. In allow mode the chips are
    // green and the helper says only-these pass; in deny mode they're red and
    // the helper says these-are-skipped. perLabel tweaks the copy for labels
    // (a set) vs a scalar title/author.
    function renderFilterWithMode(cfg) {
      var isAllow = cfg.mode === 'allow';
      var chipBg = isAllow ? 'rgba(34,197,94,0.15)' : 'rgba(248,81,73,0.15)';
      var chipColor = isAllow ? 'var(--green)' : 'var(--red)';
      var chipBorder = isAllow ? 'rgba(34,197,94,0.3)' : 'rgba(248,81,73,0.3)';
      var help;
      if (isAllow) {
        help = cfg.perLabel
          ? 'Only ' + cfg.unit + 's carrying one of these labels are worked; everything else is skipped.'
          : 'Only ' + cfg.unit + 's whose ' + cfg.noun + ' matches are worked; everything else is skipped.';
        if ((cfg.list || []).length === 0) help += ' (List is empty — filter is off until you add a pattern.)';
      } else {
        help = cfg.perLabel
          ? cfg.unit.charAt(0).toUpperCase() + cfg.unit.slice(1) + 's carrying any of these labels are skipped; everything else is worked.'
          : cfg.unit.charAt(0).toUpperCase() + cfg.unit.slice(1) + 's whose ' + cfg.noun + ' matches are skipped; everything else is worked.';
      }
      function seg(m, text) {
        var on = cfg.mode === m;
        return '<button data-action="setHubFilterMode" data-arg0="' + cfg.modeKey + '" data-arg1="' + m + '" ' +
          'style="padding:3px 12px;border:1px solid var(--border);cursor:pointer;font-size:0.72rem;' +
          (m === 'allow' ? 'border-radius:6px 0 0 6px;' : 'border-radius:0 6px 6px 0;border-left:none;') +
          (on ? 'background:' + (m === 'allow' ? 'var(--green)' : 'var(--red)') + ';color:#fff;font-weight:600;' : 'background:var(--bg);color:var(--muted);') +
          '">' + text + '</button>';
      }
      var chips = (cfg.list || []).map(function(v) {
        return '<span style="display:inline-flex;align-items:center;gap:var(--sp-2);padding:var(--sp-1) var(--sp-4);border-radius:var(--r-pill);font-size:0.72rem;background:' + chipBg + ';color:' + chipColor + ';border:1px solid ' + chipBorder + '">' +
          esc(v) + ' <span data-action="removeHubFilter" data-arg0="' + cfg.listKey + '" data-arg1="' + esc(v) + '" style="cursor:pointer;opacity:0.7">✕</span></span>';
      }).join('');
      return '<div class="config-field">' +
        '<label>' + cfg.label + ' ' + settingHelpMark('contributor-relay', '', cfg.label, 'Choose a mode, then add patterns. Supports wildcards (*) and regex (/pattern/).') + '</label>' +
        '<div style="display:inline-flex;margin-bottom:var(--sp-3)">' + seg('allow', 'Allow only these') + seg('deny', 'Deny these') + '</div>' +
        '<div class="fs-xs text-muted mb-3">' + help + '</div>' +
        '<div style="display:flex;flex-wrap:wrap;gap:var(--sp-2);margin-bottom:var(--sp-2)">' + chips + '</div>' +
        '<div style="display:flex;gap:var(--sp-2)"><input type="text" id="' + cfg.inputId + '" placeholder="' + cfg.placeholder + '" style="flex:1" ' +
          'data-enter-action="addHubFilter" data-arg0="' + cfg.listKey + '" data-arg1="' + cfg.inputId + '" data-prevent="1">' +
          '<button class="hv-btn btn-primary btn-sm" data-action="addHubFilter" data-arg0="' + cfg.listKey + '" data-arg1="' + cfg.inputId + '">Add</button></div>' +
        '</div>';
    }

    // setHubFilterMode switches a filter between allow and deny mode.
    function setHubFilterMode(modeKey, mode) {
      if (!_configState.data.hub) _configState.data.hub = {};
      _configState.data.hub[modeKey] = mode;
      markDirty('hub', modeKey, mode);
      renderConfigTab('Hub');
    }

    function addModelPreset(val) {
      if (!_configState.data.hub) _configState.data.hub = {};
      if (!_configState.data.hub.contribute_allow_models) _configState.data.hub.contribute_allow_models = [];
      if (_configState.data.hub.contribute_allow_models.indexOf(val) === -1) {
        _configState.data.hub.contribute_allow_models.push(val);
        markDirty('hub', 'contribute_allow_models', _configState.data.hub.contribute_allow_models);
      }
      renderConfigTab('Hub');
    }

    function addHubFilter(key, inputId) {
      var input = document.getElementById(inputId);
      var val = (input.value || '').trim();
      if (!val) return;
      if (!_configState.data.hub) _configState.data.hub = {};
      if (!_configState.data.hub[key]) _configState.data.hub[key] = [];
      if (_configState.data.hub[key].indexOf(val) === -1) {
        _configState.data.hub[key].push(val);
        markDirty('hub', key, _configState.data.hub[key]);
      }
      input.value = '';
      renderConfigTab('Hub');
    }

    function removeHubFilter(key, val) {
      if (!_configState.data.hub || !_configState.data.hub[key]) return;
      _configState.data.hub[key] = _configState.data.hub[key].filter(function(v) { return v !== val; });
      markDirty('hub', key, _configState.data.hub[key]);
      renderConfigTab('Hub');
    }

    function setSnapshotFrameAncestorsFromText(value) {
      const origins = (value || '').split(/\r?\n|,/).map(function(v) { return v.trim(); }).filter(Boolean);
      if (!_configState.data.hub) _configState.data.hub = {};
      _configState.data.hub.snapshot_frame_ancestors = origins;
      markDirty('hub', 'snapshot_frame_ancestors', origins);
      renderConfigTab('Hub');
    }

    // modelPreferenceActivityHTML renders GET /api/config/model-preference: the
    // waiting workers, the items kept for one of them and the last hand-outs.
    function modelPreferenceActivityHTML(data) {
      const group = function(n) { return n > 0 ? 'group ' + n : 'not listed'; };
      const when = function(t) { return t ? formatDashboardDateTime(t) : '—'; };
      const table = function(title, heads, rows, empty) {
        if (!rows.length) return '<div class="mt-2"><strong>' + title + '</strong>: ' + empty + '</div>';
        return '<div class="mt-2"><strong>' + title + '</strong></div><table class="hv-upstream-watch-table"><thead><tr>' +
          heads.map(function(h) { return '<th>' + h + '</th>'; }).join('') + '</tr></thead><tbody>' +
          rows.map(function(cells) { return '<tr>' + cells.map(function(c) { return '<td>' + esc(String(c)) + '</td>'; }).join('') + '</tr>'; }).join('') +
          '</tbody></table>';
      };
      return table('Waiting for work', ['Contributor', 'Role', 'Model', 'Preference'],
        (data.waiting || []).map(function(w) { return [w.login, w.role || 'none', w.model || 'not reported', group(w.group)]; }), 'nobody') +
        table('Kept for a waiting worker', ['Item', 'Contributor', 'Preference', 'Until'],
          (data.kept || []).map(function(k) { return [k.item, k.login, group(k.group), when(k.until)]; }), 'nothing') +
        table('Last hand-outs', ['When', 'Item', 'Contributor', 'Model', 'Preference'],
          (data.recent || []).map(function(r) { return [when(r.at), r.repo + '#' + r.number, r.login, r.model || 'not reported', group(r.group)]; }),
          'none since the hive started or the preference was set');
    }

    async function loadModelPreferenceActivity() {
      const out = document.getElementById('hub-model-preference-activity');
      if (!out) return;
      out.textContent = 'Loading…';
      try {
        const res = await fetch('/api/config/model-preference');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        out.innerHTML = modelPreferenceActivityHTML(await res.json());
      } catch (err) {
        out.textContent = 'Could not load who got work: ' + err.message;
      }
    }

    function setContributeModelPreferenceFromText(value) {
      const groups = (value || '').split(/\r?\n/).map(function(v) { return v.trim(); }).filter(Boolean);
      if (!_configState.data.hub) _configState.data.hub = {};
      _configState.data.hub.contribute_model_preference = groups;
      markDirty('hub', 'contribute_model_preference', groups);
    }

    function setContributeAcceptedModelNamesFromText(value) {
      const names = (value || '').split(/\r?\n/).map(function(v) { return v.trim(); }).filter(Boolean);
      if (!_configState.data.hub) _configState.data.hub = {};
      _configState.data.hub.contribute_accepted_model_names = names;
      markDirty('hub', 'contribute_accepted_model_names', names);
    }

    function setContributeHelpLinksFromText(value) {
      const links = (value || '').split(/\r?\n/).map(function(line) {
        line = line.trim();
        if (!line) return null;
        var i = line.indexOf('|');
        if (i < 0) return { label: line, url: '' };
        return { label: line.slice(0, i).trim(), url: line.slice(i + 1).trim() };
      }).filter(Boolean);
      if (!_configState.data.hub) _configState.data.hub = {};
      _configState.data.hub.contribute_help_links = links;
      markDirty('hub', 'contribute_help_links', links);
    }

    function setTierLimit(tier, key, val) {
      if (!_configState.data.hub) _configState.data.hub = {};
      if (!_configState.data.hub.tier_limits) _configState.data.hub.tier_limits = {};
      if (!_configState.data.hub.tier_limits[tier]) _configState.data.hub.tier_limits[tier] = {};
      _configState.data.hub.tier_limits[tier][key] = val;
      markDirty('hub', 'tier_limits', _configState.data.hub.tier_limits);
    }

    function toggleContribRepo(el, repoFull) {
      if (!_configState.data.hub) _configState.data.hub = {};
      var disabled = _configState.data.hub.disabled_repos || [];
      var isOn = el.classList.contains('on');
      if (isOn) {
        if (contribRepoMatchingDisabledEntries(repoFull, disabled).length === 0) disabled.push(repoFull);
      } else {
        var blockers = contribRepoMatchingDisabledEntries(repoFull, disabled);
        var wildcardBlockers = blockers.filter(function(r) { return String(r || '').indexOf('*') >= 0 || contribRepoIsRegexEntry(r); });
        if (wildcardBlockers.length) {
          showToast('This repo is disabled by wildcard or regex disabled_repos entry: ' + wildcardBlockers.join(', '), 'error');
          renderConfigTab('Hub');
          return;
        }
        disabled = disabled.filter(function(r) { return !contribRepoDisabledEntryMatches(repoFull, r); });
      }
      _configState.data.hub.disabled_repos = disabled;
      markDirty('hub', 'disabled_repos', disabled);
      renderConfigTab('Hub');
    }

    function toggleContribTier(el, tier) {
      el.classList.toggle('on');
      if (!_configState.data.hub) _configState.data.hub = {};
      var disabled = _configState.data.hub.disabled_tiers || [];
      if (el.classList.contains('on')) {
        disabled = disabled.filter(function(t) { return t !== tier; });
      } else {
        if (disabled.indexOf(tier) === -1) disabled.push(tier);
      }
      _configState.data.hub.disabled_tiers = disabled;
      markDirty('hub', 'disabled_tiers', disabled);
    }

    // ---- Settings -> Hub -> per-contributor model exceptions (#24114) ----
    // The exception fields live on each contributor profile, not in hive.yaml,
    // so this panel reads them from the owner-authenticated contributor list
    // and writes through the same PUT/DELETE /api/contributors/{id}/model-exception
    // routes the API exposes. The list endpoint is not public, and the public
    // /api/contribute/fleet response never carries an exception (the server
    // pins that in contribute_model_exception_test.go).
    const HUB_EXCEPTION_DEFAULT_DAYS = 14;
    const HUB_EXCEPTION_EFFORT_LADDER = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max'];

    function hubExceptionLadder() {
      const hub = (_configState.data && _configState.data.hub) || {};
      const ladder = hub.contribute_reasoning_effort_ladder;
      return (Array.isArray(ladder) && ladder.length ? ladder : HUB_EXCEPTION_EFFORT_LADDER);
    }

    // Go's encoding/json emits a zero time.Time (the deliberate "no expiry"
    // sentinel) as "0001-01-01T00:00:00Z" even with omitempty, so anything
    // before 2000 is no expiry, matching ExpiresAt.IsZero on the server.
    function hubExceptionExpiry(value) {
      if (!value) return null;
      const t = new Date(value).getTime();
      if (isNaN(t) || t <= Date.UTC(2000, 0, 1)) return null;
      return t;
    }

    function hubExceptionDate(value) {
      if (hubExceptionExpiry(value) === null) return '';
      return formatDashboardDate(value);
    }

    // hubExceptionState says whether an exception is in force. The server is
    // authoritative; this only mirrors it for display so the owner sees an
    // expired or revoked grant instead of a silently dead row.
    function hubExceptionState(profile, now) {
      const ex = profile.model_exception || {};
      if (profile.trust_tier === 'revoked') return { active: false, why: 'contributor revoked' };
      const at = hubExceptionExpiry(ex.expires_at);
      if (at !== null && at <= now) return { active: false, why: 'expired ' + hubExceptionDate(ex.expires_at) };
      return { active: true, why: at !== null ? 'until ' + hubExceptionDate(ex.expires_at) : 'no expiry' };
    }

    // hubExceptionResult is the short test reading the issue asks for: how the
    // contributor's PRs since the grant ended. It uses the recent per-PR rows
    // the contributors API already carries, so it never invents a run ledger.
    function hubExceptionResult(profile, stats) {
      const ex = profile.model_exception || {};
      const entry = stats && stats[String(profile.github_username || '').toLowerCase()];
      const rows = (entry && entry.prs) || [];
      if (!rows.length || !ex.granted_at) return '';
      const since = new Date(ex.granted_at).getTime();
      if (isNaN(since)) return '';
      let opened = 0, merged = 0, closed = 0, firstPass = 0;
      rows.forEach(function(r) {
        const at = new Date(r.grabbed_at || '').getTime();
        if (isNaN(at) || at < since) return;
        opened++;
        if (r.state === 'merged') merged++;
        else if (r.state === 'closed' || r.state === 'abandoned') closed++;
        if (!r.rework_ci && !r.rework_review) firstPass++;
      });
      if (!opened) return '';
      const rate = Math.round((firstPass / opened) * 100);
      return opened + ' opened, ' + merged + ' merged, ' + closed + ' closed, ' + rate + '% first pass since the grant';
    }

    function renderModelExceptions(profiles, stats) {
      const now = Date.now();
      const rows = profiles.filter(function(p) { return p && p.model_exception; });
      rows.sort(function(a, b) {
        const sa = hubExceptionState(a, now).active ? 0 : 1;
        const sb = hubExceptionState(b, now).active ? 0 : 1;
        if (sa !== sb) return sa - sb;
        const ea = hubExceptionExpiry(a.model_exception.expires_at) || 0;
        const eb = hubExceptionExpiry(b.model_exception.expires_at) || 0;
        return ea - eb || String(a.github_username || '').localeCompare(String(b.github_username || ''));
      });

      let list;
      if (!rows.length) {
        list = '<div class="fs-xs text-muted hub-exc-empty">No contributor has an exception. The Model Filter above applies to everyone.</div>';
      } else {
        list = '<div class="hub-exc-list">' + rows.map(function(p) {
          const ex = p.model_exception || {};
          const state = hubExceptionState(p, now);
          const badge = state.active
            ? '<span class="hub-exc-badge hub-exc-badge-active">testing</span>'
            : '<span class="hub-exc-badge">inactive</span>';
          const models = (ex.models || []).map(function(m) {
            return '<code>' + esc(m) + '</code>';
          }).join(', ') || '<span class="text-muted">no model widening</span>';
          const effort = ex.min_reasoning_effort
            ? '<code>' + esc(ex.min_reasoning_effort) + '</code>'
            : '<span class="text-muted">hive floor</span>';
          const result = hubExceptionResult(p, stats);
          return '<div class="hub-exc-row" data-hub-exception="' + esc(p.github_username) + '">' +
            '<div class="hub-exc-head">' +
              '<strong>' + esc(p.github_username || p.contributor_id) + '</strong>' + badge +
              '<span class="fs-xs text-muted">' + esc(state.why) + '</span>' +
              '<button class="hv-btn btn-danger btn-sm hub-exc-remove" data-ux-tier="advanced" data-action="removeModelException" data-arg0="' + esc(p.github_username) + '" data-arg-types="s">Remove</button>' +
            '</div>' +
            '<div class="fs-xs hub-exc-line">Models: ' + models + ' &middot; Effort: ' + effort + '</div>' +
            (ex.note ? '<div class="fs-xs text-muted hub-exc-line">' + esc(ex.note) + '</div>' : '') +
            (result ? '<div class="fs-xs hub-exc-line">' + esc(result) + '</div>' : '') +
            '<div class="fs-xs text-muted hub-exc-line">Granted ' + esc(hubExceptionDate(ex.granted_at) || 'unknown') + ' by ' + esc(ex.granted_by || 'owner') + '</div>' +
          '</div>';
        }).join('') + '</div>';
      }

      const effortOptions = ['<option value="">keep the hive floor</option>', '<option value="none">no floor</option>']
        .concat(hubExceptionLadder().map(function(e) { return '<option value="' + esc(e) + '">' + esc(e) + '</option>'; }))
        .join('');
      const form = '<div class="fs-xs text-muted hub-exc-intro">Grant an exception. The default is ' + HUB_EXCEPTION_DEFAULT_DAYS + ' days; no expiry is a deliberate choice.</div>' +
        '<div class="config-field-row">' +
          '<div class="config-field"><label for="hub-exc-login">GitHub login</label><input type="text" id="hub-exc-login" data-ux-tier="advanced" placeholder="octocat"></div>' +
          '<div class="config-field"><label for="hub-exc-models">Models</label><input type="text" id="hub-exc-models" data-ux-tier="advanced" placeholder="gpt-x*, /claude-opus-\\d/"></div>' +
        '</div>' +
        '<div class="config-field-row">' +
          '<div class="config-field"><label for="hub-exc-effort">Effort floor</label><select id="hub-exc-effort" data-ux-tier="advanced">' + effortOptions + '</select></div>' +
          '<div class="config-field"><label for="hub-exc-days">Days</label><input type="number" id="hub-exc-days" data-ux-tier="advanced" min="1" max="365" value="' + HUB_EXCEPTION_DEFAULT_DAYS + '">' +
            '<label class="hub-exc-check"><input type="checkbox" id="hub-exc-noexpiry" data-ux-tier="advanced"> No expiry</label></div>' +
        '</div>' +
        '<div class="config-field"><label for="hub-exc-note">Why (optional)</label><input type="text" id="hub-exc-note" data-ux-tier="advanced" maxlength="500" placeholder="testing gpt-x for two weeks"></div>' +
        '<button class="hv-btn btn-primary btn-sm" data-ux-tier="advanced" data-action="grantModelException">Grant exception</button>';

      return list + form;
    }

    async function loadModelExceptions() {
      const panel = document.getElementById('hub-model-exceptions');
      if (!panel) return;
      try {
        const res = await fetch('/api/contributors', { headers: _inceptionAuthHeaders() });
        const data = await res.json().catch(function() { return {}; });
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        // The tab can close or another load can land while this one is in
        // flight; only paint the panel that is still on screen.
        if (!document.getElementById('hub-model-exceptions')) return;
        panel.innerHTML = renderModelExceptions(data.contributors || [], data.clanker_stats || {});
      } catch (e) {
        panel.innerHTML = '<div class="fs-xs hub-exc-error">Could not load exceptions: ' + esc(e.message || String(e)) + '</div>';
      }
    }

    async function grantModelException() {
      const login = ((document.getElementById('hub-exc-login') || {}).value || '').trim();
      const modelsText = ((document.getElementById('hub-exc-models') || {}).value || '').trim();
      const effort = ((document.getElementById('hub-exc-effort') || {}).value || '').trim();
      const noExpiry = !!((document.getElementById('hub-exc-noexpiry') || {}).checked);
      const days = parseInt(((document.getElementById('hub-exc-days') || {}).value || ''), 10);
      const note = ((document.getElementById('hub-exc-note') || {}).value || '').trim();
      if (!login) { showToast('Enter the contributor GitHub login', 'error'); return; }
      const models = modelsText.split(',').map(function(m) { return m.trim(); }).filter(Boolean);
      if (!models.length && !effort) { showToast('Name at least one model or choose an effort floor', 'error'); return; }
      const body = { models: models, min_reasoning_effort: effort, no_expiry: noExpiry, note: note };
      if (!noExpiry && days >= 1) body.expires_in_days = days;
      try {
        const res = await fetch('/api/contributors/' + encodeURIComponent(login) + '/model-exception', {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, _inceptionAuthHeaders()),
          body: JSON.stringify(body),
        });
        const data = await res.json().catch(function() { return {}; });
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast('Exception granted to ' + login, 'success');
        loadModelExceptions();
      } catch (e) {
        showToast('Could not grant the exception: ' + (e.message || String(e)), 'error');
      }
    }

    async function removeModelException(login) {
      if (!login) return;
      try {
        const res = await fetch('/api/contributors/' + encodeURIComponent(login) + '/model-exception', {
          method: 'DELETE',
          headers: _inceptionAuthHeaders(),
        });
        const data = await res.json().catch(function() { return {}; });
        if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
        showToast('Exception removed for ' + login, 'success');
        loadModelExceptions();
      } catch (e) {
        showToast('Could not remove the exception: ' + (e.message || String(e)), 'error');
      }
    }
