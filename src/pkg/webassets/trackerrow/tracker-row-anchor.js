    // Which strip segment a stage lights: main stages light themselves,
    // 040 shares the PR in progress column with 030, 060 shares CI / Review
    // with 050, 095 and 100 share the Merge gate column with 080, detours
    // light the segment they branch from (stageTrackerColumn in Go).
    // kind is 'issue' or 'pr': an issue parked on a person (045, or a
    // pre-045 085) is parked before any PR exists, so it lights Actionable
    // rather than the merge gate. item (optional) is the row: once a merge
    // call has been made on its head (merge_gate.state merging /
    // merge-failed) the outcome is a Merge gate matter whatever numeric
    // stage the lane fell back to — hivecommons/docs#512 drew "Merge
    // failed" in CI / Review because the PR sat at 060.
    //
    // The column follows the CURRENT state, never the highest stage the
    // row once reached: a PR under repair (stageTrackerUnderRepair) lights
    // CI / Review even when a stale merge_gate ("merge-failed" from the
    // attempt that found the conflict) or a planner-ordered merge_train
    // still rides on the record — hive's own #15574 read "Fixing" under
    // Merge queue after "fell back to Fixing — conflicting".
    // An item with NO stage at all (stage 0, the payload's "None": the
    // 000-new row before the stage-label pass has placed it) is the newest
    // thing on the board, not the furthest behind. It lights the Open column
    // here like any other unplaced row, but only a genuinely New one leads
    // the 'furthest' sort (stageTrackerSortKey also requires the payload
    // `new` block, so held, blocked, draft and filtered stage-0 rows keep
    // their tier): with the Open anchor (0) as its only ordering key it
    // sorted below every row that was already moving, several pages in
    // (hivecommons/hive#25848 — see stageTrackerSortKey's `unplaced`).
    function stageTrackerUnplacedStage(stage) {
      return (Number(stage) || 0) === 0;
    }
    function stageTrackerAnchor(stage, stages, kind, item, presentation) {
      const cur = Number(stage) || 0;
      if (cur >= STAGE_TRACKER_TERMINAL) return STAGE_TRACKER_TERMINAL;
      // A native 010 stage can survive after the ONE admission ladder refuses
      // the issue. The resolved Simple state is the worker-availability
      // projection: it moves a structurally withheld row to Open without
      // rewriting its GitHub stage label.
      if (presentation !== false && kind === 'issue' && item && item.withheld &&
          item.simple && item.simple.stage === 'Open') return 0;
      // Backend evidence owns this presentation mapping, never a label or
      // client-side interpretation of a CI failure. Native stages stay intact.
      const displayHeadMatches = item && item.code_activity && String(item.code_activity.head || '') === String(item.head || '');
      if (presentation !== false && cur < 80 && displayHeadMatches && (Number(item.display_column) === 30 || Number(item.display_column) === 50)) return Number(item.display_column);
      // Older payloads can identify owner waits/adoption, but cannot prove
      // coding. Keep their native words; never use this fallback for counts/sort.
      if (presentation !== false && item && !item.code_activity && !item.merge_gate && !item.merge_train && [71, 72, 74].includes(cur)) {
        if (item.push && ['pushed', 'checking'].includes(item.push.state)) return 50;
        return STAGE_TRACKER_PR_COLUMN;
      }
      // Under repair past 030 → CI / Review, before any gate or train
      // promotion. The one park the predicate also names, 085 needs
      // decision, stays at the gate: the person decides there.
      const repairing = typeof stageTrackerUnderRepair === 'function' && !!stageTrackerUnderRepair(cur, item && item.reason);
      if (repairing && cur > STAGE_TRACKER_PR_COLUMN && cur !== STAGE_TRACKER_NEEDS_DECISION) return 50;
      const mg = item && item.merge_gate;
      const refusal = mg && mg.state === 'merge-failed'
        ? mg.merge_failed_kind || (typeof stageTrackerMergeRefusalFromRaw === 'function' ? stageTrackerMergeRefusalFromRaw(String(mg.merge_failed || '')).kind : '') : '';
      if ((cur === 50 || cur === 60) && refusal === 'checks-pending') return 50;
      if (mg && (mg.state === 'merging' || mg.state === 'merge-failed') && cur > STAGE_TRACKER_PR_COLUMN) return STAGE_TRACKER_MERGE_COLUMN;
      // A merge-train member is a Merge queue matter too, 1st included:
      // the train's facts are mirrored onto its head while the head still
      // sits at 050/070, and hive's own #15400 ("1st") lit CI / Review
      // next to its 2nd-place sibling in Merge queue (hivecommons/hive#15395).
      if (item && item.merge_train && item.merge_train.state && cur > STAGE_TRACKER_PR_COLUMN) return STAGE_TRACKER_MERGE_COLUMN;
      // A person owes a step on the PR itself (085 under hive:unauthorized,
      // a reviewer's question, CI running or red on the head — not
      // merge-ready): the row lights its REAL stage, CI / Review, with the
      // merge-queue chevron empty and PR in progress passed; the human gate
      // rides as the needs-human pill, never as a chevron of its own
      // (hivecommons/hive#16524, #17327, #17453).
      if (kind === 'pr' && typeof stageTrackerPersonActsOnPR === 'function' && stageTrackerPersonActsOnPR(item)) return 50;
      if (cur === STAGE_TRACKER_ISSUE_NEEDS_DECISION || cur === STAGE_TRACKER_TRIAGE_NEEDED || cur === STAGE_TRACKER_POSSIBLY_EXISTS || cur === STAGE_TRACKER_OPEN_FOR_DISCUSSION) return STAGE_TRACKER_ISSUE_DECISION_COLUMN;
      if (cur === STAGE_TRACKER_NEEDS_DECISION && kind === 'issue') return STAGE_TRACKER_ISSUE_DECISION_COLUMN;
      if (STAGE_TRACKER_PATH.indexOf(cur) >= 0) return cur;
      if (cur === 40) return STAGE_TRACKER_PR_COLUMN;
      // 060 reviewed is pre-admission (approved, CI pending or red; it can
      // regress to 070): it lights CI / Review (50), never the merge gate.
      if (cur === 60) return 50;
      if (cur === STAGE_TRACKER_PRE_MERGE_SOAK || cur === 100) return STAGE_TRACKER_MERGE_COLUMN;
      const st = (stages || []).find(x => Number(x.number) === cur) || {};
      let from = Number(st.branch_from) || 0;
      if (from === 60) from = 50;
      return STAGE_TRACKER_PATH.indexOf(from) >= 0 ? from : 0;
    }
