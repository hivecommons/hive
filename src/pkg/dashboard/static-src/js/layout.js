    var _dashboardNavPeekSectionId = null;
    function navPeekExpand(sectionId) {
      const section = document.getElementById(sectionId);
      if (!section || section.getAttribute('data-nav-peek') === '1' || !isSectionCollapsed(sectionId)) return false;
      toggleSection(sectionId, { collapsed: false, persist: false, navPeek: true });
      section.setAttribute('data-nav-peek', '1');
      _dashboardNavPeekSectionId = sectionId;
      return true;
    }
    function navPeekRestore(nextSectionId) {
      let sectionId = _dashboardNavPeekSectionId;
      let section = sectionId ? document.getElementById(sectionId) : null;
      if (!section || section.getAttribute('data-nav-peek') !== '1') {
        section = document.querySelector('[data-nav-peek="1"]');
        sectionId = section && section.id;
      }
      if (!sectionId || sectionId === nextSectionId) return false;
      _dashboardNavPeekSectionId = null;
      if (!section || section.getAttribute('data-nav-peek') !== '1') return false;
      section.removeAttribute('data-nav-peek');
      if (!isSectionCollapsed(sectionId)) return false;
      toggleSection(sectionId, { collapsed: true, persist: false, navPeek: true });
      return true;
    }
    // ── Dashboard section layout: drag/keyboard reorder, persisted per viewer ──
    // Keyed by stable top-level section ids. Saved shape: {v:1,main:[...]}; unknown
    // ids are dropped and newly added sections are appended in template order.
    var DASHBOARD_LAYOUT_KEY='hive.dashboard.layout';
    var DASHBOARD_LAYOUT_VERSION=1;
    var DASHBOARD_LAYOUT_REGIONS=['aside'];
    var DASHBOARD_LAYOUT_TEMPLATE={main:['overview-section','governor','runs-section','pr-throughput-section','repos-section','activity-monitor-section','knowledge-section','search-section','inbox-section','calendar-section','meetings-section','customers-section','review-queue-section','contributors-section','advisory-section','token-panel','cost-panel','sessions-section','acmm-eval-section','debug-section','audit-section','approvals-section','nous-section','logs-section','agents-section','agent-activity-section','faq-section']};
    var DASHBOARD_LAYOUT_GRIP_SELECTOR='[data-dashboard-grip]';
    var DASHBOARD_LAYOUT_CARD_SELECTOR='[data-dashboard-section]';
    var DASHBOARD_LAYOUT_ANCHOR_ID='dash-notices';
    var DASHBOARD_LAYOUT_PRESETS_KEY='hive.layout.presets';
    var DASHBOARD_LAYOUT_APPLIED_KEY='hive.layout.applied';
    var DASHBOARD_HIDDEN_SECTIONS_KEY='hive.dashboard.hiddenSections';
    var DASHBOARD_HIDE_DENYLIST=['overview-section'];
    var DASHBOARD_LAYOUT_SNAPSHOT_VERSION=1;
    var DASHBOARD_LAYOUT_SPANS=['full','half','third'];
    var DASHBOARD_LAYOUT_PRESET_LIMIT=5;
    var DASHBOARD_LAYOUT_DEFAULT_NAME='My layout';
    var DASHBOARD_REVIEW_MIGRATION_KEY='hive.dashboard.reviewSectionMigrated';
    function dashboardAliasSectionId(id){if(id==='review-pipeline-section')return 'review-queue-section';if(id==='inception-section')return 'sessions-section';return id;}
    function dashboardMigrateReviewSectionStorage(){try{if(localStorage.getItem(DASHBOARD_REVIEW_MIGRATION_KEY)==='1')return;['hive-section-collapsed-review-queue-section','hive-section-collapsed-review-pipeline-section'].forEach(function(k){localStorage.removeItem(k);});var raw=localStorage.getItem(DASHBOARD_HIDDEN_SECTIONS_KEY);if(raw){var arr=JSON.parse(raw);if(Array.isArray(arr)){arr=arr.map(dashboardAliasSectionId).filter(function(id,i,a){return id!=='review-queue-section'&&dashboardCanHideSection(id)&&a.indexOf(id)===i;});if(arr.length)localStorage.setItem(DASHBOARD_HIDDEN_SECTIONS_KEY,JSON.stringify(arr));else localStorage.removeItem(DASHBOARD_HIDDEN_SECTIONS_KEY);}}var layoutRaw=localStorage.getItem(DASHBOARD_LAYOUT_KEY);if(layoutRaw){var layout=JSON.parse(layoutRaw);if(layout&&Array.isArray(layout.main)){layout.main=layout.main.map(dashboardAliasSectionId).filter(function(id,i,a){return a.indexOf(id)===i;});localStorage.setItem(DASHBOARD_LAYOUT_KEY,JSON.stringify(layout));}}localStorage.setItem(DASHBOARD_REVIEW_MIGRATION_KEY,'1');}catch(e){}}
    dashboardSeedCollapseDefaults();
    dashboardMigrateReviewSectionStorage();
    var dashboardDragState=null;
    var dashboardKeyboardSnapshot=null;
    function dashboardFeatureEnabled(name){try{return !!(window._lastStatus&&window._lastStatus.features&&window._lastStatus.features[name]===true);}catch(e){return false;}}
    function experimentLabEnabled(){return dashboardFeatureEnabled('experiment_lab');}
    function customersFeatureEnabled(){return window._customersEnabled===true;}
    function sessionsFeatureEnabled(){return window._sessionsEnabled===true;}
    function dashboardFeatureSectionHidden(id){id=dashboardAliasSectionId(id);if(id==='sessions-section')return !sessionsFeatureEnabled();if(id==='customers-section')return !customersFeatureEnabled();return id==='nous-section'&&!experimentLabEnabled();}
    function dashboardCanHideSection(id){id=dashboardAliasSectionId(id);return DASHBOARD_LAYOUT_TEMPLATE.main.indexOf(id)>=0&&DASHBOARD_HIDE_DENYLIST.indexOf(id)<0&&!dashboardFeatureSectionHidden(id);}
    function dashboardHiddenSectionsRead(){try{var raw=localStorage.getItem(DASHBOARD_HIDDEN_SECTIONS_KEY),arr=raw?JSON.parse(raw):[];return Array.isArray(arr)?arr.filter(function(id,i){return dashboardCanHideSection(id)&&arr.indexOf(id)===i;}):[];}catch(e){return [];}}
    function dashboardHiddenSectionsWrite(ids){try{var valid=(ids||[]).filter(function(id,i,a){return dashboardCanHideSection(id)&&a.indexOf(id)===i;});if(valid.length)localStorage.setItem(DASHBOARD_HIDDEN_SECTIONS_KEY,JSON.stringify(valid));else localStorage.removeItem(DASHBOARD_HIDDEN_SECTIONS_KEY);}catch(e){}dashboardUpdateLayoutMenuState();}
    function dashboardSectionHidden(id){return dashboardHiddenSectionsRead().indexOf(id)>=0;}
    function dashboardFirstVisibleSectionId(exclude){var hidden=dashboardHiddenSectionsRead();return dashboardLayoutNormalize(dashboardLayoutCurrent()).main.find(function(id){return id!==exclude&&hidden.indexOf(id)<0&&!dashboardFeatureSectionHidden(id);})||'overview-section';}
    function dashboardApplyHiddenSections(){var hidden=dashboardHiddenSectionsRead();DASHBOARD_LAYOUT_TEMPLATE.main.forEach(function(id){var isHidden=hidden.indexOf(id)>=0,section=document.getElementById(id);if(section){section.classList.toggle('dashboard-section-hidden',isHidden);}var item=document.querySelector('.oc-nav-item[data-section="'+id+'"]');if(item){item.classList.toggle('oc-nav-item-hidden',isHidden);if(isHidden)item.setAttribute('aria-disabled','true');else item.removeAttribute('aria-disabled');item.title=isHidden?'Hidden from the dashboard. Click to unhide this section.':'';var btn=item.querySelector(':scope > .oc-nav-hide-toggle');if(btn){var label=(item.querySelector('.oc-nav-text')||item).textContent.trim()||id;btn.textContent=isHidden?'👁':'⊘';btn.title=isHidden?'Unhide '+label:'Hide '+label;btn.setAttribute('aria-label',(isHidden?'Unhide ':'Hide ')+label);btn.setAttribute('aria-pressed',isHidden?'true':'false');}}});}
    function dashboardSetSectionHidden(sectionId,hidden){if(!dashboardCanHideSection(sectionId))return;var ids=dashboardHiddenSectionsRead().filter(function(id){return id!==sectionId;});if(hidden)ids.push(sectionId);dashboardHiddenSectionsWrite(ids);dashboardApplyHiddenSections();dashboardLayoutAnnounce((hidden?'Hid ':'Unhid ')+sectionId+'.');var active=document.querySelector('.oc-nav-item.active[data-section="'+sectionId+'"]');if(hidden&&active){active.classList.remove('active');ocNavigate(dashboardFirstVisibleSectionId(sectionId),true);}}
    function toggleDashboardSectionHidden(sectionId){if(sectionId&&typeof sectionId==='object')sectionId=sectionId.getAttribute&&sectionId.getAttribute('data-section');if(!sectionId)return;var wasHidden=dashboardSectionHidden(sectionId);dashboardSetSectionHidden(sectionId,!wasHidden);if(wasHidden)ocNavigate(sectionId);}
    function dashboardEnsureSections(){DASHBOARD_LAYOUT_TEMPLATE.main.forEach(function(id){var el=document.getElementById(id);if(el&&!el.getAttribute('data-dashboard-section'))el.setAttribute('data-dashboard-section',id);});dashboardApplyHiddenSections();}
    function dashboardRegionEl(name){return document.getElementById('hive-dashboard-root');}
    function dashboardCardEl(id){return document.querySelector('[data-dashboard-section="'+id+'"]');}
    function dashboardLayoutAnnounce(msg){var live=document.getElementById('dashboard-layout-live');if(live)live.textContent=msg;}
    function dashboardLayoutCardName(card){var h=card&&card.querySelector('.dash-card-title,.gov-title,.token-title,.cost-title,.section-header-toggle h2,.section-header-toggle,.section-label');if(h){var clone=h.cloneNode(true);Array.prototype.forEach.call(clone.querySelectorAll('button,.section-help-mark'),function(b){b.remove();});var txt=clone.textContent.trim();if(txt)return txt.replace(/^▼\s*/,'');}return card?card.getAttribute('data-dashboard-section'):'section';}
    function dashboardLayoutAllIds(){return DASHBOARD_LAYOUT_TEMPLATE.main.filter(function(id){return !dashboardFeatureSectionHidden(id);});}
    function dashboardLayoutRead(){try{var raw=localStorage.getItem(DASHBOARD_LAYOUT_KEY);return raw?JSON.parse(raw):null;}catch(e){return null;}}
    function dashboardLayoutCurrent(){var out={v:DASHBOARD_LAYOUT_VERSION,main:[]};var region=dashboardRegionEl('main');if(!region)return out;Array.prototype.forEach.call(region.querySelectorAll(':scope > '+DASHBOARD_LAYOUT_CARD_SELECTOR),function(card){var id=card.getAttribute('data-dashboard-section');if(id&&!dashboardFeatureSectionHidden(id))out.main.push(id);});return out;}
    // Sections missing from a saved layout (added after the layout was
    // saved) slot in next to their template neighbour instead of being
    // appended after the trailing FAQ section (#9426).
    function dashboardLayoutNormalize(saved){var valid=dashboardLayoutAllIds(),seen={},out={v:DASHBOARD_LAYOUT_VERSION,main:[]};var arr=saved&&Array.isArray(saved.main)?saved.main:[];arr.forEach(function(id){id=dashboardAliasSectionId(id);if(valid.indexOf(id)<0||seen[id])return;seen[id]=true;out.main.push(id);});var tpl=valid;tpl.forEach(function(id,i){if(seen[id])return;seen[id]=true;var at=-1;for(var j=i-1;j>=0&&at<0;j--){at=out.main.indexOf(tpl[j]);}if(at>=0){out.main.splice(at+1,0,id);return;}var before=out.main.length;for(var k=i+1;k<tpl.length;k++){var idx=out.main.indexOf(tpl[k]);if(idx>=0){before=idx;break;}}out.main.splice(before,0,id);});return out;}
    function dashboardLayoutEquals(a,b){a=dashboardLayoutNormalize(a);b=dashboardLayoutNormalize(b);if(a.main.length!==b.main.length)return false;for(var i=0;i<a.main.length;i++){if(a.main[i]!==b.main[i])return false;}return true;}
    function dashboardLayoutExtraKeys(){var keys=[];try{for(var i=0;i<localStorage.length;i++){var k=localStorage.key(i)||'';if(k.indexOf('hive-repos-pill-filter:')===0||k.indexOf('hive-repo-card-widths:')===0||k.indexOf(AGENT_COMPACT_LS_PREFIX)===0||k===ALL_AGENTS_COMPACT_KEY||k.indexOf('hive-agent-card-layout:')===0||k.indexOf('hive.repo.tile.order')===0||k.indexOf('hive.repo-tile.order')===0||k.indexOf('hive.repoTile.order')===0||k.indexOf('hive.dashboard.repoTileOrder')===0)keys.push(k);}}catch(e){}keys.sort();return keys;}
    function dashboardLayoutSnapshot(){var collapsed={},hidden={},extras={};dashboardLayoutAllIds().forEach(function(id){if(isSectionCollapsed(id))collapsed[id]=true;});dashboardHiddenSectionsRead().forEach(function(id){hidden[id]=true;});dashboardLayoutExtraKeys().forEach(function(k){try{var v=localStorage.getItem(k);if(v!==null)extras[k]=v;}catch(e){}});return {v:DASHBOARD_LAYOUT_SNAPSHOT_VERSION,layout:dashboardLayoutNormalize(dashboardLayoutCurrent()),collapsed:collapsed,hidden:hidden,extras:extras,spans:dashboardLayoutSpansRead(),regions:dashboardLayoutRegionsRead(),widgets:(typeof hiveSkinWidgetPrefs==='function'?hiveSkinWidgetPrefs():{}),navGroupOrder:(typeof navGroupsSnapshotOrder==='function'?navGroupsSnapshotOrder():[]),navGroupCollapsed:(typeof navGroupsSnapshotCollapsed==='function'?navGroupsSnapshotCollapsed():{})};}
    // Sidebar group order and collapsed groups (#23545) ride in the snapshot
    // as navGroupOrder and navGroupCollapsed; js/nav-groups.js owns them. A
    // snapshot without them (older presets, exports and skins) means the
    // default group order with every group expanded.
    // Spans and regions (RFC #22969 S-16/S-17) ride in the layout snapshot
    // beside order, collapse and hide, so a skin's arrangement and a
    // viewer's tweaks save, export and compare as one document.
    // The Control panel (agents-section) is a reserved full-width card: its
    // collapsed header carries the per-agent tile strip, which overlaps the
    // title in a half or third column. A skin cannot narrow it, and a snapshot
    // saved by an older skin that asked for half still renders full. Keep in
    // step with FullWidthSections in pkg/dashboard/skin/layout.go.
    function dashboardReservedFullWidth(id){return id==='agents-section';}
    function dashboardLayoutSpansRead(){var spans={};dashboardLayoutAllIds().forEach(function(id){var el=dashboardCardEl(id);if(!el)return;// A reserved section is not part of the skin's span document: it always
      // renders full (dashboardApplySpansRegions), so reporting it here would
      // make the default layout compare as "custom (unsaved)" after a reset.
      if(dashboardReservedFullWidth(id))return;if(el.classList.contains('span-third'))spans[id]='third';else if(el.classList.contains('span-half'))spans[id]='half';else if(el.classList.contains('span-full'))spans[id]='full';});return spans;}
    function dashboardLayoutRegionsRead(){var regions={};var aside=dashboardLayoutAllIds().filter(function(id){var el=dashboardCardEl(id);return !!(el&&el.classList.contains('region-aside'));});if(aside.length)regions.aside=aside;return regions;}
    // A half or third span only makes sense when the sections after it fill the
    // rest of its row; a lone half (or a pair of thirds) leaves an empty gap and
    // renders full instead. Mirrors fillRowSpans in
    // pkg/dashboard/skin/layout.go, and runs for saved snapshots too, so an old
    // snapshot with a lone half is corrected on apply. Regions place sections in
    // their own container, so aside members are left alone.
    function dashboardRowFillSpans(order, spans, aside, hidden){
      var cols={half:6,third:4,full:12},out={},i;
      hidden=hidden||[];
      for(i=0;i<order.length;i++)if(Object.prototype.hasOwnProperty.call(spans,order[i]))out[order[i]]=spans[order[i]];
      function isAway(id){return aside.indexOf(id)>=0;}
      function isHidden(id){return hidden.indexOf(id)>=0;}
      function colOf(id){var s=out[id];if(!s)return 12;return cols[s]||0;}
      function part(id){var s=out[id];return !!s&&(s==='half'||s==='third');}
      for(i=0;i<order.length;){
        if(isHidden(order[i])||isAway(order[i])||!part(order[i])){i++;continue;}
        var total=colOf(order[i]),end=i+1;
        while(end<order.length&&total<12){
          if(isHidden(order[end])){end++;continue;}
          if(isAway(order[end]))break;
          if(!part(order[end]))break;
          total+=colOf(order[end]);end++;
        }
        if(total!==12)for(var k=i;k<end;k++)if(!isHidden(order[k])&&!isAway(order[k]))out[order[k]]='full';
        i=end;
      }
      return out;
    }
    function dashboardApplySpansRegions(state){
      var spans=(state&&state.spans)||{},regions=(state&&state.regions)||{},aside=regions.aside||[],ids=dashboardLayoutAllIds();
      var hidden=[],srcHidden=state&&state.hidden;
      if(srcHidden&&typeof srcHidden==='object')for(var h=0;h<ids.length;h++)if(srcHidden[ids[h]])hidden.push(ids[h]);
      var base={};
      for(var b=0;b<ids.length;b++)if(Object.prototype.hasOwnProperty.call(spans,ids[b]))base[ids[b]]=spans[ids[b]];
      for(var r=0;r<ids.length;r++)if(dashboardReservedFullWidth(ids[r]))base[ids[r]]='full';
      var resolved=dashboardRowFillSpans(ids,base,aside,hidden);
      ids.forEach(function(id){var el=dashboardCardEl(id);if(!el)return;el.classList.remove('span-full','span-half','span-third','region-aside');var sp=resolved[id];if(sp==='half'||sp==='third'||sp==='full')el.classList.add('span-'+sp);if(aside.indexOf(id)>=0)el.classList.add('region-aside');});
    }
    function dashboardNormalizeSnapshot(value){var src=value&&typeof value==='object'?value:{};var layout=src.layout?src.layout:src;var collapsed={},hidden={},extras={},spans={},regions={},widgets={};if(src.collapsed&&typeof src.collapsed==='object'&&!Array.isArray(src.collapsed)){dashboardLayoutAllIds().forEach(function(id){if(src.collapsed[id])collapsed[id]=true;});}if(src.hidden&&typeof src.hidden==='object'&&!Array.isArray(src.hidden)){dashboardLayoutAllIds().forEach(function(id){if(src.hidden[id]&&dashboardCanHideSection(id))hidden[id]=true;});}if(src.extras&&typeof src.extras==='object'&&!Array.isArray(src.extras)){Object.keys(src.extras).forEach(function(k){if(k.indexOf('hive-repos-pill-filter:')===0||/^hive[-.]repo/.test(k)||k.indexOf('hive-agent-card-layout:')===0||k.indexOf(AGENT_COMPACT_LS_PREFIX)===0||k===ALL_AGENTS_COMPACT_KEY)extras[k]=String(src.extras[k]);});}if(src.spans&&typeof src.spans==='object'&&!Array.isArray(src.spans)){dashboardLayoutAllIds().forEach(function(id){var sp=src.spans[id];if(DASHBOARD_LAYOUT_SPANS.indexOf(sp)>=0)spans[id]=sp;});}if(src.regions&&typeof src.regions==='object'&&!Array.isArray(src.regions)){Object.keys(src.regions).forEach(function(r){if(DASHBOARD_LAYOUT_REGIONS.indexOf(r)<0)return;var ids=Array.isArray(src.regions[r])?src.regions[r].filter(function(id){return dashboardLayoutAllIds().indexOf(id)>=0;}):[];if(ids.length)regions[r]=ids;});}if(src.widgets&&typeof src.widgets==='object'&&!Array.isArray(src.widgets)){Object.keys(src.widgets).forEach(function(id){var p=src.widgets[id];if(p&&typeof p==='object'&&typeof p.chart==='string')widgets[id]={chart:p.chart};});}var navGroupOrder=typeof navGroupsNormalizeOrder==='function'?navGroupsNormalizeOrder(Array.isArray(src.navGroupOrder)?src.navGroupOrder:null):[];var navGroupCollapsed=typeof navGroupsNormalizeCollapsed==='function'?navGroupsNormalizeCollapsed(src.navGroupCollapsed&&typeof src.navGroupCollapsed==='object'?src.navGroupCollapsed:null):{};return {v:DASHBOARD_LAYOUT_SNAPSHOT_VERSION,layout:dashboardLayoutNormalize(layout),collapsed:collapsed,hidden:hidden,extras:extras,spans:spans,regions:regions,widgets:widgets,navGroupOrder:navGroupOrder,navGroupCollapsed:navGroupCollapsed};}
    function dashboardSnapshotEquals(a,b){a=dashboardNormalizeSnapshot(a);b=dashboardNormalizeSnapshot(b);if(!dashboardLayoutEquals(a.layout,b.layout))return false;var ac=Object.keys(a.collapsed).sort(),bc=Object.keys(b.collapsed).sort();if(JSON.stringify(ac)!==JSON.stringify(bc))return false;var ah=Object.keys(a.hidden).sort(),bh=Object.keys(b.hidden).sort();if(JSON.stringify(ah)!==JSON.stringify(bh))return false;var ae=Object.keys(a.extras).sort(),be=Object.keys(b.extras).sort();if(JSON.stringify(ae)!==JSON.stringify(be))return false;for(var i=0;i<ae.length;i++){if(a.extras[ae[i]]!==b.extras[ae[i]])return false;}if(JSON.stringify(a.spans)!==JSON.stringify(b.spans))return false;if(JSON.stringify(a.regions)!==JSON.stringify(b.regions))return false;if(JSON.stringify(a.widgets)!==JSON.stringify(b.widgets))return false;if(JSON.stringify(a.navGroupOrder)!==JSON.stringify(b.navGroupOrder))return false;if(JSON.stringify(Object.keys(a.navGroupCollapsed).sort())!==JSON.stringify(Object.keys(b.navGroupCollapsed).sort()))return false;return true;}
    function dashboardLayoutDefaultCollapsed(){var collapsed={};dashboardLayoutAllIds().forEach(function(id){if(dashboardDefaultCollapsed(id))collapsed[id]=true;});return collapsed;}
    function dashboardLayoutDefaultSnapshot(){return dashboardNormalizeSnapshot({layout:null,collapsed:dashboardLayoutDefaultCollapsed(),hidden:{},extras:{}});}
    function dashboardReadLayoutPresets(){try{var raw=localStorage.getItem(DASHBOARD_LAYOUT_PRESETS_KEY);var arr=raw?JSON.parse(raw):[];return Array.isArray(arr)?arr.filter(function(p){return p&&p.id&&p.state;}).slice(0,DASHBOARD_LAYOUT_PRESET_LIMIT):[];}catch(e){return [];}}
    function dashboardWriteLayoutPresets(presets){try{localStorage.setItem(DASHBOARD_LAYOUT_PRESETS_KEY,JSON.stringify((presets||[]).slice(0,DASHBOARD_LAYOUT_PRESET_LIMIT)));}catch(e){}dashboardRenderLayoutPresets();}
    function dashboardReadAppliedLayout(){try{var raw=localStorage.getItem(DASHBOARD_LAYOUT_APPLIED_KEY);return raw?JSON.parse(raw):null;}catch(e){return null;}}
    function dashboardMarkAppliedLayout(kind,name,id,state){var applied={kind:kind||'custom',name:name||'',id:id||'',state:dashboardNormalizeSnapshot(state||dashboardLayoutSnapshot())};try{localStorage.setItem(DASHBOARD_LAYOUT_APPLIED_KEY,JSON.stringify(applied));}catch(e){}dashboardUpdateLayoutMenuState();}
    function dashboardUpdateLayoutMenuState(){var status=document.getElementById('oc-gh-menu-layout-status'),wrap=document.getElementById('oc-gh-avatar-wrap');var current=dashboardLayoutSnapshot(),applied=dashboardReadAppliedLayout(),base=applied&&applied.state?applied:{kind:'default',name:'',state:dashboardLayoutDefaultSnapshot()};var same=dashboardSnapshotEquals(current,base.state);var label='Layout: ';if(base.kind==='default')label+=same?'default':'custom (unsaved)';else label+=(base.name||'custom')+(same?'':' (modified)');if(status)status.textContent=label;if(wrap)wrap.classList.toggle('layout-unsaved',!same);if(typeof dashboardRenderLayoutPresets==='function')dashboardRenderLayoutPresets();}
    function dashboardUpdateResetButton(){dashboardUpdateLayoutMenuState();}
    function dashboardLayoutWrite(){if(window.hiveDisplayMode&&window.hiveDisplayMode())return;try{localStorage.setItem(DASHBOARD_LAYOUT_KEY,JSON.stringify(dashboardLayoutCurrent()));}catch(e){}dashboardUpdateResetButton();dashboardSortSidebar();}
    function dashboardApplySnapshotState(state){state=dashboardNormalizeSnapshot(state);try{localStorage.setItem(DASHBOARD_LAYOUT_KEY,JSON.stringify(state.layout));dashboardLayoutAllIds().forEach(function(id){writeSectionCollapsedKey(id,!!state.collapsed[id]);});dashboardHiddenSectionsWrite(Object.keys(state.hidden||{}));var keep=state.extras||{};dashboardLayoutExtraKeys().forEach(function(k){if(!Object.prototype.hasOwnProperty.call(keep,k))localStorage.removeItem(k);});Object.keys(keep).forEach(function(k){localStorage.setItem(k,keep[k]);});}catch(e){}dashboardApplyLayout(state.layout);dashboardLayoutAllIds().forEach(applySectionCollapse);dashboardApplyHiddenSections();dashboardApplySpansRegions(state);if(typeof navGroupsApplySnapshot==='function')navGroupsApplySnapshot(state.navGroupOrder,state.navGroupCollapsed);if(typeof hiveSkinWidgetPrefs==='function')hiveSkinWidgetPrefs(state.widgets||{});if(typeof repaintReposForWidth==='function')repaintReposForWidth();if(typeof renderAgents==='function')renderAgents(((window._lastStatus||{}).agents)||[]);if(typeof ocUpdateSidebarAgents==='function')ocUpdateSidebarAgents();dashboardUpdateLayoutMenuState();}
    // The owner's layout-lock policy hides the grips so viewers cannot reorder
    // or hide sections (RFC #22969 S-17). The skin layout sync sets it from
    // the policy in /api/skin/layout and /api/skins.
    function dashboardSetLayoutLocked(locked){document.body.classList.toggle('dashboard-layout-locked',!!locked);if(typeof navGroupsSyncLock==='function')navGroupsSyncLock();}
    // resetDashboardLayoutToSkin re-applies the applied skin's compiled
    // layout snapshot, the "Reset to skin" action beside the (modified)
    // state a viewer's own tweaks leave.
    function resetDashboardLayoutToSkin(){var applied=dashboardReadAppliedLayout();if(!applied||applied.kind!=='skin'||!applied.state)return;dashboardApplySnapshotState(applied.state);dashboardMarkAppliedLayout('skin',applied.name,applied.id,applied.state);dashboardLayoutAnnounce('Layout reset to '+(applied.name||'skin')+'.');showToast('Layout reset to '+(applied.name||'skin'),'success');}
    function dashboardRenderLayoutPresets(){var list=document.getElementById('oc-gh-menu-layout-list');if(!list)return;var applied=dashboardReadAppliedLayout();var skinRow=(applied&&applied.kind==='skin')?'<div class="avatar-menu-layout-snapshot"><span class="avatar-menu-layout-name" title="'+esc(applied.name||'skin')+'">'+esc(applied.name||'skin')+'</span><button type="button" class="avatar-menu-layout-action" data-action="resetDashboardLayoutToSkin" data-ux-tier="intermediate">Reset to skin</button></div>':'';var presets=dashboardReadLayoutPresets();if(!presets.length&&!skinRow){list.innerHTML='<div class="avatar-menu-layout-empty">No saved layouts yet.</div>';return;}list.innerHTML=skinRow+presets.map(function(p){return '<div class="avatar-menu-layout-snapshot"><span class="avatar-menu-layout-name" title="'+esc(p.name||DASHBOARD_LAYOUT_DEFAULT_NAME)+'">'+esc(p.name||DASHBOARD_LAYOUT_DEFAULT_NAME)+'</span><button type="button" class="avatar-menu-layout-action" data-action="applyDashboardLayoutPreset" data-arg0="'+esc(p.id)+'">Apply</button><button type="button" class="avatar-menu-layout-action" data-action="renameDashboardLayoutPreset" data-arg0="'+esc(p.id)+'">Rename</button><button type="button" class="avatar-menu-layout-action" data-action="deleteDashboardLayoutPreset" data-arg0="'+esc(p.id)+'">Delete</button></div>';}).join('');}
    function toggleDashboardLayoutPresets(){var list=document.getElementById('oc-gh-menu-layout-list'),btn=document.getElementById('oc-gh-menu-layout-saved');if(!list)return;list.hidden=!list.hidden;if(btn){btn.setAttribute('aria-expanded',String(!list.hidden));btn.textContent=list.hidden?'Saved layouts ▸':'Saved layouts ▾';}dashboardRenderLayoutPresets();}
    async function saveDashboardLayoutPreset(){var name=(await hivePrompt({title:'Save dashboard layout',message:'Name this layout snapshot.',defaultValue:DASHBOARD_LAYOUT_DEFAULT_NAME,confirmLabel:'Save'}));name=String(name||'').trim();if(!name)return;var presets=dashboardReadLayoutPresets(),now=new Date().toISOString(),state=dashboardLayoutSnapshot(),existing=presets.find(function(p){return (p.name||'').toLowerCase()===name.toLowerCase();});if(existing){existing.state=state;existing.updatedAt=now;}else{presets.unshift({id:'layout-'+Date.now().toString(36),name:name,createdAt:now,updatedAt:now,state:state});}presets=presets.slice(0,DASHBOARD_LAYOUT_PRESET_LIMIT);dashboardWriteLayoutPresets(presets);var saved=presets.find(function(p){return (p.name||'').toLowerCase()===name.toLowerCase();})||presets[0];dashboardMarkAppliedLayout('preset',saved.name,saved.id,saved.state);showToast('Layout saved as '+saved.name,'success');}
    function applyDashboardLayoutPreset(id){var p=dashboardReadLayoutPresets().find(function(x){return x.id===id;});if(!p)return;dashboardApplySnapshotState(p.state);dashboardMarkAppliedLayout('preset',p.name,p.id,p.state);dashboardLayoutAnnounce('Applied layout '+p.name+'.');showToast('Layout applied: '+p.name,'success');}
    async function renameDashboardLayoutPreset(id){var presets=dashboardReadLayoutPresets(),p=presets.find(function(x){return x.id===id;});if(!p)return;var name=(await hivePrompt({title:'Rename layout',message:'New layout name.',defaultValue:p.name||DASHBOARD_LAYOUT_DEFAULT_NAME,confirmLabel:'Rename'}));name=String(name||'').trim();if(!name)return;p.name=name;p.updatedAt=new Date().toISOString();dashboardWriteLayoutPresets(presets);var applied=dashboardReadAppliedLayout();if(applied&&applied.id===id)dashboardMarkAppliedLayout('preset',p.name,p.id,p.state);}
    async function deleteDashboardLayoutPreset(id){var presets=dashboardReadLayoutPresets(),p=presets.find(function(x){return x.id===id;});if(!p)return;if(!await hiveConfirm({title:'Delete saved layout?',message:'Delete "'+(p.name||DASHBOARD_LAYOUT_DEFAULT_NAME)+'"? The current working layout will not change.',confirmLabel:'Delete',danger:true}))return;dashboardWriteLayoutPresets(presets.filter(function(x){return x.id!==id;}));var applied=dashboardReadAppliedLayout();if(applied&&applied.id===id)dashboardMarkAppliedLayout('custom','', '', dashboardLayoutSnapshot());}
    function dashboardDownloadJSON(filename,obj){hiveExportViewer({title:filename,filename:filename,text:JSON.stringify(obj,null,2)+'\n',mime:'application/json'});}
    function setAllDashboardSectionsCollapsed(collapsed){dashboardLayoutAllIds().forEach(function(id){if(dashboardSectionHidden(id))return;toggleSection(id,{collapsed:collapsed,animate:false});});dashboardUpdateLayoutMenuState();dashboardLayoutAnnounce(collapsed?'All dashboard sections collapsed.':'All dashboard sections expanded.');}
    function expandAllDashboardSections(){setAllDashboardSectionsCollapsed(false);}
    function collapseAllDashboardSections(){setAllDashboardSectionsCollapsed(true);}
    function exportDashboardLayoutJSON(){dashboardDownloadJSON('hive-dashboard-layout.json',dashboardLayoutSnapshot());showToast('Layout JSON ready to copy','success');}
    function importDashboardLayoutJSON(){var input=document.createElement('input');input.type='file';input.accept='application/json,.json';input.addEventListener('change',function(){var file=input.files&&input.files[0];if(!file)return;var reader=new FileReader();reader.onload=function(){try{var parsed=JSON.parse(String(reader.result||''));var state=dashboardNormalizeSnapshot(parsed);dashboardApplySnapshotState(state);dashboardMarkAppliedLayout('custom','', '', state);showToast('Layout imported','success');}catch(e){showToast('Layout import failed: invalid JSON','error');}};reader.readAsText(file);});input.click();}
    async function resetDashboardLayout(){var before=dashboardLayoutSnapshot();if(!await hiveConfirm({title:'Reset layout to default?',message:'This clears your working dashboard section order, collapsed sections, hidden sections, sidebar group order and collapsed groups, and saved layout display tweaks on this device. You can undo for a few seconds after reset.',confirmLabel:'Reset layout',danger:true}))return;try{localStorage.removeItem(DASHBOARD_LAYOUT_KEY);localStorage.removeItem(DASHBOARD_HIDDEN_SECTIONS_KEY);dashboardLayoutAllIds().forEach(function(id){localStorage.removeItem(SECTION_LS_PREFIX+id);});dashboardLayoutExtraKeys().forEach(function(k){localStorage.removeItem(k);});}catch(e){}if(typeof sectionSizeResetAll==='function')sectionSizeResetAll();dashboardApplyLayout(dashboardLayoutNormalize(null));dashboardLayoutAllIds().forEach(applySectionCollapse);dashboardApplyHiddenSections();if(typeof navGroupsApplySnapshot==='function')navGroupsApplySnapshot(null,{});if(typeof repaintReposForWidth==='function')repaintReposForWidth();if(typeof renderAgents==='function')renderAgents(((window._lastStatus||{}).agents)||window._lastAgents||[]);if(typeof ocUpdateSidebarAgents==='function')ocUpdateSidebarAgents();dashboardMarkAppliedLayout('default','', '', dashboardLayoutDefaultSnapshot());dashboardLayoutAnnounce('Dashboard layout reset to the default.');showToast('Dashboard layout reset to default','info',{actionLabel:'Undo',autoDismissMs:10000,onAction:function(){dashboardApplySnapshotState(before);dashboardMarkAppliedLayout('custom','', '', before);dashboardLayoutAnnounce('Dashboard layout reset undone.');}});}
    function dashboardIsSectionNode(node){return !!(node&&node.getAttribute&&node.getAttribute('data-dashboard-section'));}
    function dashboardTopAnchor(region){var anchor=document.getElementById(DASHBOARD_LAYOUT_ANCHOR_ID);if(!region||!anchor)return null;if(anchor.parentElement!==region||region.firstElementChild!==anchor)region.insertBefore(anchor,region.firstElementChild||null);return anchor;}
    function dashboardPinNoticeAnchor(region){var anchor=dashboardTopAnchor(region);if(!region||!anchor||!region.children)return;var children=Array.prototype.slice.call(region.children),moved=[];for(var i=0;i<children.length&&children[i]!==anchor;i++){if(dashboardIsSectionNode(children[i]))moved.push(children[i]);}if(!moved.length)return;var ref=anchor.nextElementSibling||null;moved.forEach(function(card){region.insertBefore(card,ref);});dashboardTopAnchor(region);}
    function dashboardFirstSection(region){if(!region)return null;dashboardPinNoticeAnchor(region);var anchor=dashboardTopAnchor(region);if(anchor&&region.children){var after=false,children=Array.prototype.slice.call(region.children);for(var i=0;i<children.length;i++){if(children[i]===anchor){after=true;continue;}if(after&&dashboardIsSectionNode(children[i]))return children[i];}}return region.querySelector(':scope > '+DASHBOARD_LAYOUT_CARD_SELECTOR);}
    function dashboardInsertSection(region,card,before){if(!region||!card)return;dashboardPinNoticeAnchor(region);if(before){var anchor=dashboardTopAnchor(region);if(anchor&&region.children){var children=Array.prototype.slice.call(region.children),anchorIdx=children.indexOf(anchor),beforeIdx=children.indexOf(before);if(anchorIdx>=0&&beforeIdx>=0&&beforeIdx<=anchorIdx)before=dashboardFirstSection(region);}region.insertBefore(card,before);dashboardPinNoticeAnchor(region);return;}var sections=region.querySelectorAll(':scope > '+DASHBOARD_LAYOUT_CARD_SELECTOR);var last=sections.length?sections[sections.length-1]:null;if(last&&last!==card){var siblings=Array.prototype.slice.call(region.children),next=siblings[siblings.indexOf(last)+1]||null;region.insertBefore(card,next);}else region.appendChild(card);dashboardPinNoticeAnchor(region);}
    // Every status frame applies the layout again, and re-inserting a section
    // that is already in place is not free: moving a node resets the scroll
    // position inside it, so a reader inside a fixed-size section was thrown
    // back to its top on each refresh (hivecommons/hive#27640). The sections
    // are only moved when the wanted ones are not already in the wanted
    // order under the root (a section that is not part of the layout, its
    // feature off, may sit between them).
    function dashboardApplyLayout(layout){var region=dashboardRegionEl('main');if(!region)return;dashboardPinNoticeAnchor(region);var ids=(layout&&layout.main)||[];var want=ids.filter(function(id){return !dashboardFeatureSectionHidden(id)&&!!dashboardCardEl(id);});var have=Array.prototype.map.call(region.querySelectorAll(':scope > '+DASHBOARD_LAYOUT_CARD_SELECTOR),function(c){return c.getAttribute('data-dashboard-section');}).filter(function(id){return want.indexOf(id)>=0;});var inPlace=want.length===have.length&&want.every(function(id,i){return id===have[i];});if(!inPlace){for(var i=ids.length-1;i>=0;i--){if(dashboardFeatureSectionHidden(ids[i]))continue;var card=dashboardCardEl(ids[i]);if(card)dashboardInsertSection(region,card,dashboardFirstSection(region));}}dashboardApplyHiddenSections();dashboardUpdateResetButton();dashboardSortSidebar();}
    // Sidebar nav links for layout sections. A link authored inside a named
    // sidebar group other than the Dashboard group (Collaborate, Resources,
    // Intelligence, Admin, Help) belongs to that group: it keeps its place and
    // order there, and only links that live in #dashboard-section-nav-group are
    // sorted, dragged and re-homed by the layout. The main-page card order,
    // collapse defaults and hide toggles still cover every layout section.
    var DASHBOARD_SIDEBAR_HOME_ID='dashboard-section-nav-group';
    function dashboardSidebarLayoutItems(){var order=dashboardLayoutNormalize(dashboardLayoutCurrent()).main,rank={};order.forEach(function(id,i){rank[id]=i;});return Array.prototype.slice.call(document.querySelectorAll('.oc-nav-item[data-section]')).filter(function(item){return rank[item.getAttribute('data-section')]!==undefined;});}
    function dashboardSidebarItemInOwnGroup(item,home){var group=item.closest&&item.closest('.oc-nav-group');return !!group&&group!==home;}
    function dashboardSidebarNavItems(){var home=document.getElementById(DASHBOARD_SIDEBAR_HOME_ID);if(!home)return [];return dashboardSidebarLayoutItems().filter(function(item){return !dashboardSidebarItemInOwnGroup(item,home);});}
    function dashboardEnsureSidebarHandles(){var draggable=dashboardSidebarNavItems();dashboardSidebarLayoutItems().forEach(function(item){var sectionId=item.getAttribute('data-section'),label=(item.querySelector('.oc-nav-text')||item).textContent.trim()||sectionId;if(draggable.indexOf(item)>=0&&!item.querySelector(':scope > .oc-nav-drag-handle')){var handle=document.createElement('button');handle.type='button';handle.className='oc-nav-drag-handle';handle.draggable=true;handle.setAttribute('data-nav-order-grip','dashboard');handle.setAttribute('data-section',sectionId);handle.setAttribute('data-stop','1');handle.setAttribute('aria-label','Move '+label+' section');handle.setAttribute('aria-pressed','false');handle.title='Drag or focus and press Alt+↑/↓ to reorder';handle.textContent='⠿';item.insertBefore(handle,item.firstChild);}if(dashboardCanHideSection(sectionId)&&!item.querySelector(':scope > .oc-nav-hide-toggle')){var hide=document.createElement('button');hide.type='button';hide.className='oc-nav-hide-toggle';hide.setAttribute('data-action','toggleDashboardSectionHidden');hide.setAttribute('data-arg0',sectionId);hide.setAttribute('data-section',sectionId);hide.setAttribute('data-stop','1');hide.setAttribute('aria-label','Hide '+label);hide.setAttribute('aria-pressed','false');hide.title='Hide '+label;hide.textContent='⊘';item.appendChild(hide);}});dashboardApplyHiddenSections();}
    function dashboardSidebarLayoutFromDom(){var ids=dashboardSidebarNavItems().map(function(item){return item.getAttribute('data-section');}).filter(Boolean),moved={},k=0;ids.forEach(function(id){moved[id]=true;});var main=dashboardLayoutNormalize(dashboardLayoutCurrent()).main.map(function(id){return moved[id]?ids[k++]:id;});return dashboardLayoutNormalize({v:DASHBOARD_LAYOUT_VERSION,main:main.concat(ids.slice(k))});}
    function dashboardApplyOrderFromSidebar(){var layout=dashboardSidebarLayoutFromDom();dashboardApplyLayout(layout);dashboardLayoutWrite();dashboardLayoutAnnounce('Dashboard sidebar order saved.');}
    function dashboardSortSidebar(){var order=dashboardLayoutNormalize(dashboardLayoutCurrent()).main,rank={};order.forEach(function(id,i){rank[id]=i;});var home=document.getElementById(DASHBOARD_SIDEBAR_HOME_ID);if(!home)return;var items=dashboardSidebarNavItems();var rankOf=function(el){var r=rank[el.getAttribute('data-section')];return r===undefined?order.length:r;};items.sort(function(a,b){return rankOf(a)-rankOf(b);});items.forEach(function(item){home.appendChild(item);});dashboardEnsureSidebarHandles();if(typeof navGroupsRefresh==='function'){navGroupsRefresh();}else{Array.prototype.forEach.call(document.querySelectorAll('.oc-nav-group'),function(group){if(group===home||group.id==='oc-agent-nav-group'){group.hidden=false;return;}group.hidden=group.querySelectorAll('.oc-nav-item').length===0;});}}
    function dashboardLayoutSlot(region,x,y,skip){var cards=Array.prototype.filter.call(region.querySelectorAll(':scope > '+DASHBOARD_LAYOUT_CARD_SELECTOR),function(c){return c!==skip;});if(!cards.length)return {region:region,before:null};var best=null,bestDist=Infinity;cards.forEach(function(card){var rect=card.getBoundingClientRect(),before=y<(rect.top+rect.height/2),anchor=before?rect.top:rect.bottom,dist=Math.abs(y-anchor)+Math.abs(x-(rect.left+rect.width/2));if(dist<bestDist){bestDist=dist;best={region:region,before:before?card:card.nextElementSibling};}});return best||{region:region,before:null};}
    function dashboardNearestRegion(x,y){return dashboardRegionEl('main');}
    function dashboardMoveIndicator(slot){var indicator=dashboardDragState&&dashboardDragState.indicator;if(!indicator||!slot||!slot.region)return;dashboardInsertSection(slot.region,indicator,slot.before);}
    function dashboardClearIndicator(){if(dashboardDragState&&dashboardDragState.indicator&&dashboardDragState.indicator.parentElement)dashboardDragState.indicator.parentElement.removeChild(dashboardDragState.indicator);}
    function dashboardStartDrag(ev,grip){if(ev.button!==undefined&&ev.button!==0)return;if(document.body.classList.contains('dashboard-layout-locked'))return;var card=grip.closest(DASHBOARD_LAYOUT_CARD_SELECTOR);if(!card)return;ev.preventDefault();var rect=card.getBoundingClientRect();var ghost=card.cloneNode(true);ghost.classList.add('dashboard-section-ghost');ghost.style.width=rect.width+'px';ghost.style.left='0';ghost.style.top='0';ghost.style.setProperty('--dashboard-ghost-x',rect.left+'px');ghost.style.setProperty('--dashboard-ghost-y',rect.top+'px');var indicator=document.createElement('div');indicator.className='dashboard-drop-indicator';card.classList.add('dashboard-drag-source');document.body.appendChild(ghost);dashboardDragState={card:card,grip:grip,ghost:ghost,indicator:indicator,dx:ev.clientX-rect.left,dy:ev.clientY-rect.top,slot:null};try{grip.setPointerCapture(ev.pointerId);}catch(e){}grip.setAttribute('aria-pressed','true');dashboardLayoutAnnounce('Moving '+dashboardLayoutCardName(card)+'.');dashboardDragMove(ev);}
    function dashboardDragMove(ev){if(!dashboardDragState)return;var x=ev.clientX-dashboardDragState.dx,y=ev.clientY-dashboardDragState.dy;dashboardDragState.ghost.style.setProperty('--dashboard-ghost-x',x+'px');dashboardDragState.ghost.style.setProperty('--dashboard-ghost-y',y+'px');var region=dashboardNearestRegion(ev.clientX,ev.clientY),slot=dashboardLayoutSlot(region,ev.clientX,ev.clientY,dashboardDragState.card);dashboardDragState.slot=slot;dashboardMoveIndicator(slot);}
    function dashboardEndDrag(save){if(!dashboardDragState)return;var st=dashboardDragState;dashboardClearIndicator();if(st.ghost&&st.ghost.parentElement)st.ghost.parentElement.removeChild(st.ghost);st.card.classList.remove('dashboard-drag-source');st.grip.setAttribute('aria-pressed','false');if(save&&st.slot&&st.slot.region){dashboardInsertSection(st.slot.region,st.card,st.slot.before);dashboardLayoutWrite();dashboardLayoutAnnounce(dashboardLayoutCardName(st.card)+' moved.');}else{dashboardLayoutAnnounce('Move cancelled.');}dashboardDragState=null;}
    function dashboardRestoreSnapshot(){if(!dashboardKeyboardSnapshot)return;dashboardApplyLayout(dashboardKeyboardSnapshot);dashboardLayoutWrite();dashboardKeyboardSnapshot=dashboardLayoutCurrent();dashboardLayoutAnnounce('Keyboard reorder cancelled.');}
    function dashboardMoveCardByKeyboard(card,key){var current=card.parentElement;if(key==='ArrowUp'){var prev=card.previousElementSibling;while(prev&&!prev.matches(DASHBOARD_LAYOUT_CARD_SELECTOR))prev=prev.previousElementSibling;if(prev)dashboardInsertSection(current,card,prev);}else if(key==='ArrowDown'){var next=card.nextElementSibling;while(next&&!next.matches(DASHBOARD_LAYOUT_CARD_SELECTOR))next=next.nextElementSibling;if(next)dashboardInsertSection(current,next,card);}dashboardLayoutWrite();dashboardLayoutAnnounce(dashboardLayoutCardName(card)+' moved.');}
    // ── Fixed-height sections with a persisted drag-to-resize bar (#27644) ──
    // Sections grow and shrink as their data arrives, which moves everything
    // below them (Safari has no scroll anchoring). Every dashboard section
    // therefore gets a recommended default height and scrolls inside it, so
    // data arriving, growing, shrinking or failing never changes the layout
    // of the page; while a self-rendering section is still empty, a
    // placeholder of the same size shows in its place. A drag bar on the
    // bottom edge resizes the section with mouse, touch and keyboard, and
    // the chosen height is kept per section in localStorage, so it survives
    // reloads, restarts and upgrades. Section ids an upgrade removes simply
    // fall back to their recommended default.
    const SECTION_HEIGHT_LS_KEY = 'hive.dashboard.section-heights';
    const SECTION_HEIGHT_MIN = 160;
    const SECTION_HEIGHT_MAX = 2400;
    const SECTION_HEIGHT_STEP = 40;
    const SECTION_HEIGHT_DEFAULT = 420;
    // Recommended default height per section, in px. A section without an
    // entry uses SECTION_HEIGHT_DEFAULT. The height shapes only the scroll
    // box, never the data, so it is safe to tune per section.
    const SECTION_RECOMMENDED_HEIGHTS = {
      'overview-section': 460,
      'governor': 440,
      'runs-section': 380,
      'pr-throughput-section': 520,
      'repos-section': 560,
      'activity-monitor-section': 560,
      'knowledge-section': 460,
      'search-section': 420,
      'inbox-section': 420,
      'review-queue-section': 480,
      'advisory-section': 560,
      'token-panel': 440,
      'cost-panel': 440,
      'agents-section': 520,
      'agent-activity-section': 480,
      'logs-section': 520,
    };
    // The audit log's table is already a fixed-height, resizable scroll box with
    // its own saved height (hive.audit.panel.height). A second box around it
    // would nest two scroll areas and two saved heights.
    const SECTION_HEIGHT_OWN = new Set(['audit-section']);
    /** Saved section heights: { sectionId: px }, or {} when none are saved. */
    function sectionHeightsRead() {
      try {
        const raw = JSON.parse(localStorage.getItem(SECTION_HEIGHT_LS_KEY) || '{}');
        return raw && typeof raw === 'object' ? raw : {};
      } catch (e) { return {}; }
    }
    function sectionHeightsWrite(map) {
      try {
        if (map && Object.keys(map).length) localStorage.setItem(SECTION_HEIGHT_LS_KEY, JSON.stringify(map));
        else localStorage.removeItem(SECTION_HEIGHT_LS_KEY);
      } catch (e) { /* storage unavailable: resizing works, it just won't persist */ }
    }
    /** The operator's saved height for a section, or null when absent or invalid. */
    function sectionHeightSaved(sectionId) {
      const h = Number(sectionHeightsRead()[sectionId]);
      return Number.isFinite(h) && h >= SECTION_HEIGHT_MIN ? sectionHeightClamp(h) : null;
    }
    /** Recommended default height for a section. */
    function sectionHeightRecommended(sectionId) {
      const h = Number(SECTION_RECOMMENDED_HEIGHTS[sectionId]);
      return Number.isFinite(h) && h >= SECTION_HEIGHT_MIN ? h : SECTION_HEIGHT_DEFAULT;
    }
    /** The height a section renders with: the saved choice, else the default. */
    function sectionHeightFor(sectionId) {
      const saved = sectionHeightSaved(sectionId);
      return saved === null ? sectionHeightRecommended(sectionId) : saved;
    }
    function sectionHeightClamp(h) {
      return Math.round(Math.max(SECTION_HEIGHT_MIN, Math.min(SECTION_HEIGHT_MAX, h)));
    }
    /** Remember (a height) or forget (null) a section's height. */
    function sectionHeightSave(sectionId, h) {
      const map = sectionHeightsRead();
      if (h === null || h === undefined) delete map[sectionId];
      else map[sectionId] = sectionHeightClamp(h);
      sectionHeightsWrite(map);
    }
    /** The element that scrolls inside a resizable section: its direct
     *  .section-body / .dash-card-body, or null when it has none yet
     *  (governor, token and cost panels render one later). */
    function sectionScrollBody(section) {
      const children = Array.from((section && section.children) || []);
      for (const child of children) {
        if (!child.classList) continue;
        if (child.classList.contains('section-body') || child.classList.contains('dash-card-body')) return child;
        if (child.classList.contains('dash-card')) {
          for (const inner of Array.from(child.children || [])) {
            if (inner.classList && inner.classList.contains('dash-card-body')) return inner;
          }
        }
      }
      return null;
    }
    /** Find the section's drag bar, creating it on first use. A renderer that
     *  re-writes the section detaches the bar, so the same bar is put back and a
     *  drag in progress takes its pointer again. */
    function sectionResizeBar(section) {
      if (!section) return null;
      for (const child of Array.from(section.children || [])) {
        if (child.classList && child.classList.contains('section-resize')) return child;
      }
      const detached = section._sectionResizeBar;
      if (detached) {
        section.appendChild(detached);
        if (detached._dragPointerId !== undefined) {
          try {
            detached.setPointerCapture(detached._dragPointerId);
            detached.focus({ preventScroll: true });
          } catch (e) { /* the pointer is already gone */ }
        }
        return detached;
      }
      if (!document.createElement) return null;
      const bar = document.createElement('div');
      section._sectionResizeBar = bar;
      bar.className = 'section-resize';
      bar.setAttribute('role', 'separator');
      bar.setAttribute('aria-orientation', 'horizontal');
      bar.setAttribute('aria-label', 'Resize ' + section.getAttribute('data-dashboard-section') + ' section height');
      bar.setAttribute('tabindex', '0');
      bar.title = 'Drag, or press ↑ / ↓, to resize this section. Double-click to reset.';
      section.appendChild(bar);
      return bar;
    }
    /** Apply a section's height (saved choice or default) and mirror it on the bar. */
    function sectionHeightApply(section) {
      if (!section) return null;
      const sectionId = section.getAttribute('data-dashboard-section');
      const h = sectionHeightFor(sectionId);
      section.style.setProperty('--section-h', h + 'px');
      const bar = sectionResizeBar(section);
      if (bar) {
        bar.setAttribute('aria-valuemin', String(SECTION_HEIGHT_MIN));
        bar.setAttribute('aria-valuemax', String(SECTION_HEIGHT_MAX));
        bar.setAttribute('aria-valuenow', String(h));
      }
      return h;
    }
    /** Drop the saved height and go back to the recommended default. */
    function sectionHeightReset(section) {
      if (!section) return;
      sectionHeightSave(section.getAttribute('data-dashboard-section'), null);
      sectionHeightApply(section);
    }
    /** True when the section holds rendered content; the bar itself does not count. */
    function sectionHasContent(section) {
      for (const child of Array.from((section && section.children) || [])) {
        if (!child.classList || !child.classList.contains('section-resize')) return true;
      }
      return false;
    }
    /** While a self-rendering section is still empty, hold its height behind
     *  a placeholder of the same size; drop the placeholder once content arrives. */
    function sectionLoadingUpdate(section) {
      if (!section) return;
      if (sectionScrollBody(section) || sectionHasContent(section)) {
        section.removeAttribute('data-section-loading');
        return;
      }
      section.setAttribute('data-section-loading', '1');
    }
    /** Sections that render their own markup (governor, token and cost
     *  panels) are re-written by their renderers, which drops the bar and
     *  replaces the scroll box. A childList observer puts the bar back, scrolls
     *  the new box to where the reader was, and clears the loading placeholder
     *  when the first content lands. */
    function sectionResizeObserve(section) {
      if (!section || section._sectionResizeObserver || typeof MutationObserver !== 'function') return;
      let scrollBody = sectionScrollBody(section);
      let scrollTop = 0;
      // A detached box reads scrollTop 0, so the position is kept as the reader
      // scrolls. Scroll events do not bubble, hence the capture listener.
      section.addEventListener('scroll', function (ev) {
        if (ev.target === scrollBody) scrollTop = scrollBody.scrollTop;
      }, true);
      section._sectionResizeObserver = new MutationObserver(function () {
        const body = sectionScrollBody(section);
        if (body !== scrollBody) {
          scrollBody = body;
          if (body && scrollTop) body.scrollTop = scrollTop;
        }
        sectionResizeWire(section);
        sectionLoadingUpdate(section);
      });
      section._sectionResizeObserver.observe(section, { childList: true });
    }
    /** Wire one section's drag bar: mouse, touch and keyboard resizing. */
    function sectionResizeWire(section) {
      const bar = sectionResizeBar(section);
      if (!bar || bar.getAttribute('data-section-resize-wired') === '1') return;
      bar.setAttribute('data-section-resize-wired', '1');
      const sectionId = section.getAttribute('data-dashboard-section');
      let drag = null;
      const end = (save) => {
        if (!drag) return;
        const d = drag;
        drag = null;
        bar._dragPointerId = undefined;
        section.classList.remove('section-resizing');
        if (save && d.height !== null) sectionHeightSave(sectionId, d.height);
        else sectionHeightApply(section);
      };
      bar.addEventListener('pointerdown', (ev) => {
        if (ev.button) return;
        ev.preventDefault();
        try { bar.focus(); } catch (e) { /* not focusable in every host */ }
        const body = sectionScrollBody(section) || section;
        const rect = body.getBoundingClientRect ? body.getBoundingClientRect() : null;
        drag = { y: ev.clientY, start: rect && rect.height >= SECTION_HEIGHT_MIN ? rect.height : sectionHeightFor(sectionId), height: null };
        section.classList.add('section-resizing');
        bar._dragPointerId = ev.pointerId;
        try { bar.setPointerCapture(ev.pointerId); } catch (e) { /* pointer capture unsupported */ }
      });
      bar.addEventListener('pointermove', (ev) => {
        if (!drag) return;
        drag.height = sectionHeightClamp(drag.start + (ev.clientY - drag.y));
        section.style.setProperty('--section-h', drag.height + 'px');
        bar.setAttribute('aria-valuenow', String(drag.height));
      });
      bar.addEventListener('pointerup', () => end(true));
      bar.addEventListener('pointercancel', () => end(false));
      bar.addEventListener('dblclick', (ev) => { ev.preventDefault(); sectionHeightReset(section); });
      bar.addEventListener('keydown', (ev) => {
        if (ev.key === 'Escape') { end(false); return; }
        if (ev.key !== 'ArrowUp' && ev.key !== 'ArrowDown') return;
        ev.preventDefault();
        const next = sectionHeightClamp(sectionHeightFor(sectionId) + (ev.key === 'ArrowUp' ? SECTION_HEIGHT_STEP : -SECTION_HEIGHT_STEP));
        sectionHeightSave(sectionId, next);
        sectionHeightApply(section);
        if (typeof dashboardLayoutAnnounce === 'function') dashboardLayoutAnnounce(sectionId + ' section height ' + next + ' pixels.');
      });
    }
    /** Make every dashboard section fixed-height and resizable (#27644), except
     *  the ones that manage their own height. */
    function initSectionResize() {
      const sections = document.querySelectorAll('[data-dashboard-section]');
      Array.prototype.forEach.call(sections, function (section) {
        if (!section.getAttribute || SECTION_HEIGHT_OWN.has(section.getAttribute('data-dashboard-section'))) return;
        if (section.getAttribute('data-section-resizable') !== '1') {
          section.setAttribute('data-section-resizable', '1');
          sectionHeightApply(section);
          sectionLoadingUpdate(section);
          // A section without a body yet renders itself later; keep its bar
          // alive across the re-writes its renderer does.
          if (!sectionScrollBody(section)) sectionResizeObserve(section);
        }
        sectionResizeWire(section);
      });
    }
    function initDashboardSectionLayout(){dashboardEnsureSections();initializeDashboardSectionCards();initSectionResize();dashboardApplyLayout(dashboardLayoutNormalize(dashboardLayoutRead()));var root=dashboardRegionEl('main');if(!root)return;root.addEventListener('click',function(ev){var grip=ev.target.closest&&ev.target.closest(DASHBOARD_LAYOUT_GRIP_SELECTOR);if(grip){ev.preventDefault();ev.stopPropagation();}},true);root.addEventListener('pointerdown',function(ev){var grip=ev.target.closest&&ev.target.closest(DASHBOARD_LAYOUT_GRIP_SELECTOR);if(grip)dashboardStartDrag(ev,grip);});root.addEventListener('pointermove',function(ev){if(dashboardDragState){ev.preventDefault();dashboardDragMove(ev);}});root.addEventListener('pointerup',function(ev){if(dashboardDragState){ev.preventDefault();dashboardEndDrag(true);}});root.addEventListener('pointercancel',function(){dashboardEndDrag(false);});root.addEventListener('keydown',function(ev){var grip=ev.target.closest&&ev.target.closest(DASHBOARD_LAYOUT_GRIP_SELECTOR);if(!grip)return;var key=ev.key,card=grip.closest(DASHBOARD_LAYOUT_CARD_SELECTOR);if(!card)return;if(key===' '||key==='Enter'){ev.preventDefault();var active=grip.getAttribute('aria-pressed')==='true';if(active){dashboardKeyboardSnapshot=dashboardLayoutCurrent();grip.setAttribute('aria-pressed','false');dashboardLayoutAnnounce('Dropped '+dashboardLayoutCardName(card)+'.');}else{dashboardKeyboardSnapshot=dashboardLayoutCurrent();grip.setAttribute('aria-pressed','true');dashboardLayoutAnnounce('Picked up '+dashboardLayoutCardName(card)+'. Use arrow keys to move, Escape to cancel.');}return;}if(key==='Escape'){ev.preventDefault();dashboardRestoreSnapshot();grip.setAttribute('aria-pressed','false');return;}if(key==='ArrowUp'||key==='ArrowDown'){ev.preventDefault();if(!dashboardKeyboardSnapshot)dashboardKeyboardSnapshot=dashboardLayoutCurrent();grip.setAttribute('aria-pressed','true');dashboardMoveCardByKeyboard(card,key);}});root.addEventListener('focusin',function(ev){var grip=ev.target.closest&&ev.target.closest(DASHBOARD_LAYOUT_GRIP_SELECTOR);if(grip)dashboardKeyboardSnapshot=dashboardLayoutCurrent();});root.addEventListener('focusout',function(ev){var grip=ev.target.closest&&ev.target.closest(DASHBOARD_LAYOUT_GRIP_SELECTOR);if(grip){dashboardKeyboardSnapshot=null;grip.setAttribute('aria-pressed','false');}});dashboardUpdateResetButton();initDashboardSidebarLayoutControls();}
    function initDashboardSidebarLayoutControls(){var group=document.getElementById(DASHBOARD_SIDEBAR_HOME_ID);if(!group||group.dataset.dashboardNavLayoutControls==='1')return;group.dataset.dashboardNavLayoutControls='1';var dragged=null;function clear(){group.querySelectorAll(':scope > .oc-drop-indicator').forEach(function(el){el.remove();});group.querySelectorAll('.oc-nav-item.dragging').forEach(function(el){el.classList.remove('dragging');});group.querySelectorAll('.oc-nav-drag-handle[aria-pressed="true"]').forEach(function(el){el.setAttribute('aria-pressed','false');});dragged=null;}function targetFor(y){var items=dashboardSidebarNavItems().filter(function(item){return item!==dragged;});var best=null,dist=Infinity;items.forEach(function(item){var rect=item.getBoundingClientRect(),mid=rect.top+rect.height/2,d=Math.abs(y-mid);if(d<dist){dist=d;best={item:item,after:y>mid};}});return best;}group.addEventListener('click',function(ev){var grip=ev.target.closest&&ev.target.closest('[data-nav-order-grip="dashboard"]');if(grip){ev.preventDefault();ev.stopPropagation();}},true);group.addEventListener('dragstart',function(ev){var grip=ev.target.closest&&ev.target.closest('[data-nav-order-grip="dashboard"]');if(!grip)return;dragged=grip.closest('.oc-nav-item[data-section]');if(!dragged)return;dragged.classList.add('dragging');grip.setAttribute('aria-pressed','true');ev.dataTransfer.effectAllowed='move';ev.dataTransfer.setData('text/plain',dragged.getAttribute('data-section')||'');});group.addEventListener('dragover',function(ev){if(!dragged)return;ev.preventDefault();ev.dataTransfer.dropEffect='move';group.querySelectorAll(':scope > .oc-drop-indicator').forEach(function(el){el.remove();});var t=targetFor(ev.clientY),indicator=document.createElement('div');indicator.className='oc-drop-indicator';if(t){if(t.after)t.item.after(indicator);else t.item.before(indicator);}else group.appendChild(indicator);});group.addEventListener('drop',function(ev){if(!dragged)return;ev.preventDefault();var t=targetFor(ev.clientY);if(t){if(t.after)t.item.after(dragged);else t.item.before(dragged);}else group.appendChild(dragged);dashboardApplyOrderFromSidebar();clear();});group.addEventListener('dragend',clear);group.addEventListener('keydown',function(ev){var grip=ev.target.closest&&ev.target.closest('[data-nav-order-grip="dashboard"]');if(!grip||!ev.altKey||(ev.key!=='ArrowUp'&&ev.key!=='ArrowDown'))return;var item=grip.closest('.oc-nav-item[data-section]');if(!item)return;ev.preventDefault();if(ev.key==='ArrowUp'){var prev=item.previousElementSibling;while(prev&&!(prev.matches&&prev.matches('.oc-nav-item[data-section]')))prev=prev.previousElementSibling;if(prev)group.insertBefore(item,prev);}else{var next=item.nextElementSibling;while(next&&!(next.matches&&next.matches('.oc-nav-item[data-section]')))next=next.nextElementSibling;if(next)group.insertBefore(next,item);}dashboardApplyOrderFromSidebar();var nextGrip=item.querySelector('[data-nav-order-grip="dashboard"]');if(nextGrip)nextGrip.focus();});}
    document.addEventListener('DOMContentLoaded', initDashboardSectionLayout);

    /** Check whether an agent card should be compact */
    function isAgentCompact(agentName) {
      if (localStorage.getItem(ALL_AGENTS_COMPACT_KEY) === '1') return true;
      return localStorage.getItem(AGENT_COMPACT_LS_PREFIX + agentName) === '1';
    }
    /** Persist agent compact state */
    function setAgentCompact(agentName, compact) {
      if (compact) {
        localStorage.setItem(AGENT_COMPACT_LS_PREFIX + agentName, '1');
      } else {
        localStorage.removeItem(AGENT_COMPACT_LS_PREFIX + agentName);
      }
    }
    /** Toggle compact mode for one agent card */
    function toggleAgentCompact(agentName) {
      const compact = !isAgentCompact(agentName);
      setAgentCompact(agentName, compact);
      // Clear all-agents-compact if user is expanding a single card
      if (!compact) localStorage.removeItem(ALL_AGENTS_COMPACT_KEY);
      const card = document.querySelector(`.agent-card[data-agent="${agentName}"]`);
      if (card) card.classList.toggle('compact', compact);
      if (typeof dashboardUpdateLayoutMenuState === 'function') dashboardUpdateLayoutMenuState();
    }
    /** Toggle all agent cards compact/expanded */
    function toggleAllAgentsCompact() {
      const allCompact = localStorage.getItem(ALL_AGENTS_COMPACT_KEY) === '1';
      if (allCompact) {
        localStorage.removeItem(ALL_AGENTS_COMPACT_KEY);
        document.querySelectorAll('.agent-card').forEach(c => c.classList.remove('compact'));
        // Clear all individual compact states too
        Object.keys(localStorage).forEach(k => {
          if (k.startsWith(AGENT_COMPACT_LS_PREFIX)) localStorage.removeItem(k);
        });
      } else {
        localStorage.setItem(ALL_AGENTS_COMPACT_KEY, '1');
        document.querySelectorAll('.agent-card').forEach(c => c.classList.add('compact'));
      }
      // Update button text
      const btn = document.getElementById('agents-compact-all-btn');
      if (btn) btn.textContent = localStorage.getItem(ALL_AGENTS_COMPACT_KEY) === '1' ? '⊞ Expand All' : '⊟ Compact All';
      if (typeof dashboardUpdateLayoutMenuState === 'function') dashboardUpdateLayoutMenuState();
    }

    // ── Fleet breaker (kill-switch) ──
    // A single control that pauses every running agent at once ("engage") and
    // restores exactly the agents it paused ("release"). On-demand agents and
    // any agent the operator paused themselves are never touched by a release —
    // that invariant is enforced server-side (Manager.EngageBreaker/
    // ReleaseBreaker); the UI only reflects and triggers it.
    let _fleetBreakerEngaged = false;
    // fleetBreakerChipView decides the chip's text for a breaker state and
    // viewer. An engaged breaker must always say how to get out of it
    // (#19778): an owner's chip names the action in its visible label, not
    // only in the ▶ icon, and a viewer who cannot release it here is pointed
    // at the hub My Hives page, whose ⋮ menu carries "Resume hive" — the
    // place a hub-initiated pause comes from. hubURL is '' unless the link
    // should show and the URL is http(s).
    function fleetBreakerChipView(engaged, canToggle, count, myHivesURL) {
      const held = count + ' agent' + (count === 1 ? '' : 's');
      if (!engaged) {
        return {
          label: 'running',
          ariaLabel: canToggle ? 'Fleet breaker: running — click to pause all agents' : 'Fleet breaker: running',
          title: 'Fleet breaker: pause every running agent at once. Releasing restores only the agents this breaker paused — on-demand agents and any agent you paused yourself are never touched.',
          hubURL: '',
        };
      }
      if (canToggle) {
        return {
          label: 'paused · resume',
          ariaLabel: 'Fleet breaker: paused — click to resume paused agents',
          title: 'Hive paused — the fleet breaker is holding ' + held + '. Click to resume; only the agents the breaker paused restart, on-demand and manually-paused agents stay as they are.',
          hubURL: '',
        };
      }
      const url = String(myHivesURL || '');
      const hubURL = /^https?:\/\//i.test(url) ? url : '';
      return {
        label: 'paused',
        ariaLabel: 'Fleet breaker: paused',
        title: 'Hive paused — the fleet breaker is holding ' + held + '. Only the hive owner can resume it: from this chip when signed in as owner' +
          (hubURL ? ', or from My Hives on the hub (⋮ → Resume hive).' : '.'),
        hubURL: hubURL,
      };
    }
    // Renders the topbar breaker as one status chip button: state dot + label +
    // action icon. Owners can toggle it; read-only viewers get the same chip in a
    // disabled status-only state (server also 403s non-owner POSTs) plus, while
    // engaged, a link to where they can resume it.
    function _renderFleetBreaker(engaged, agents) {
      _fleetBreakerEngaged = !!engaged;
      const wrap = document.getElementById('fleet-breaker-wrap');
      if (!wrap) return;
      wrap.style.display = '';
      const count = (agents || []).length;
      const canToggle = dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      const view = fleetBreakerChipView(_fleetBreakerEngaged, canToggle, count, window._myHivesURL);
      const btn = document.getElementById('fleet-breaker-btn2');
      if (btn) {
        const fleetStatus = statusMeta(_fleetBreakerEngaged ? 'paused' : 'running');
        const label = document.getElementById('fleet-breaker-pill');
        const dot = document.getElementById('fleet-breaker-dot');
        const icon = document.getElementById('fleet-breaker-icon');
        btn.style.display = '';
        btn.classList.toggle('paused', _fleetBreakerEngaged);
        btn.dataset.status = fleetStatus.status;
        btn.disabled = !canToggle;
        btn.setAttribute('aria-disabled', canToggle ? 'false' : 'true');
        btn.setAttribute('aria-pressed', _fleetBreakerEngaged ? 'true' : 'false');
        btn.setAttribute('aria-label', view.ariaLabel);
        btn.title = view.title;
        if (label) label.textContent = view.label;
        if (dot) dot.textContent = _fleetBreakerEngaged ? '○' : '●';
        if (icon) icon.innerHTML = _fleetBreakerEngaged
          ? '<svg viewBox="0 0 12 12" aria-hidden="true"><path d="M3.5 2.2v7.6a.6.6 0 0 0 .92.5l6-3.8a.6.6 0 0 0 0-1l-6-3.8a.6.6 0 0 0-.92.5Z"/></svg>'
          : '<svg viewBox="0 0 12 12" aria-hidden="true"><rect x="2.5" y="2" width="2.4" height="8" rx="0.6"/><rect x="7.1" y="2" width="2.4" height="8" rx="0.6"/></svg>';
      }
      // href is assigned as a property from a URL fleetBreakerChipView already
      // limited to http(s); it is never interpolated into markup.
      const hubLink = document.getElementById('fleet-breaker-hub-link');
      if (hubLink) {
        if (view.hubURL) hubLink.href = view.hubURL;
        else hubLink.removeAttribute('href');
        hubLink.hidden = !view.hubURL;
      }
      // When engaged, make it obvious the whole fleet is held.
      const section = document.getElementById('agents-section');
      if (section) section.style.outline = _fleetBreakerEngaged ? '2px solid var(--status-error)' : '';
    }
    async function refreshFleetBreakerState() {
      try {
        const res = await fetch('/api/breaker');
        const data = await res.json();
        if (data && data.ok) _renderFleetBreaker(data.engaged, data.agents);
      } catch (e) { /* leave last-known state on transient error */ }
    }
    async function toggleFleetBreaker() {
      const engaging = !_fleetBreakerEngaged;
      const path = engaging ? '/api/breaker/engage' : '/api/breaker/release';
      const btn = document.getElementById('fleet-breaker-btn2');
      if (btn) btn.disabled = true;
      try {
        const res = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' } });
        const data = await res.json();
        if (!data.ok) { showToast('Fleet breaker failed: ' + (data.error || 'unknown'), 'error'); return; }
        const n = (data.agents || []).length;
        if (engaging) showToast('Fleet breaker engaged — paused ' + n + ' agent' + (n === 1 ? '' : 's'), 'success');
        else showToast('Fleet breaker released — resumed ' + n + ' agent' + (n === 1 ? '' : 's'), 'success');
        _renderFleetBreaker(data.engaged, data.agents);
      } catch (e) {
        showToast('Fleet breaker failed: ' + e.message, 'error');
      } finally {
        if (btn) btn.disabled = !dashboardRoleAtLeast(window._hiveRole || 'read', 'owner');
      }
    }
    document.addEventListener('DOMContentLoaded', refreshFleetBreakerState);

    // ── Layout mode (Dark / Light) ──
    const LAYOUT_KEY = 'hive-layout-mode';
    const LAYOUT_MODES = ['dark', 'light'];
    // State-explicit labels: the button names the ACTION ("Switch to …"),
    // never the current mode, so it cannot be misread as a state indicator.
    // Icon-only: sun ☀ when in dark mode (click to go light), moon ☾ when in
    // light mode (click to go dark). The full meaning stays in the title tooltip.
    const LAYOUT_LABELS = { dark: '☀', light: '☾' };
    const LAYOUT_TITLES = { dark: 'Switch to Light Mode', light: 'Switch to Dark Mode' };
    function getLayout() {
      let stored = localStorage.getItem(LAYOUT_KEY) || 'light';
      if (window.hiveKioskMode && window.hiveKioskMode()) { let kt = null; try { kt = new URL(window.location.href).searchParams.get('theme'); } catch (e) {} stored = kt === 'light' ? 'light' : 'dark'; }
      if (stored === 'openclaw') { stored = 'light'; setLayout(stored); }
      if (stored === 'classic') { stored = 'dark'; setLayout(stored); }
      return LAYOUT_MODES.includes(stored) ? stored : 'light';
    }
    // Display mode (#15925) is a shared wall screen: a theme flip there
    // applies to the page only and never becomes the profile's preference.
    function setLayout(mode) { if (window.hiveDisplayMode && window.hiveDisplayMode()) return; localStorage.setItem(LAYOUT_KEY, mode); }
    function applyLayout(mode) {
      document.body.classList.toggle('light-mode', mode === 'light');
      const customStyleRoot = document.getElementById('hive-dashboard-root');
      if (customStyleRoot) { customStyleRoot.classList.toggle('light-mode', mode === 'light'); customStyleRoot.classList.toggle('dark-mode', mode !== 'light'); }
      const lbl = LAYOUT_LABELS[mode] || LAYOUT_LABELS.dark;
      const ttl = LAYOUT_TITLES[mode] || LAYOUT_TITLES.dark;
      document.querySelectorAll('.layout-toggle').forEach(btn => {
        // The top-bar trigger splits its face into a glyph plus a menu caret;
        // update only the glyph so the caret survives. Other toggles are
        // text-only.
        const glyph = btn.querySelector('.theme-menu-glyph');
        if (glyph) glyph.textContent = lbl;
        else btn.textContent = lbl;
        btn.title = ttl;
        btn.setAttribute('aria-label', ttl);
        btn.classList.toggle('active', mode !== 'dark');
      });
      // Keep the menu's single light/dark switch in step with every entry
      // point: the glyph button, the switch itself, an explicit choice, or a
      // boot-time apply. State lives here so the two controls cannot drift.
      hiveSyncThemeModeSwitch(mode);
      const sidebar = document.getElementById('oc-sidebar');
      if (sidebar) sidebar.style.display = 'flex';
      const h1 = document.querySelector('body > h1');
      if (h1) h1.style.display = 'none';
      const topbar = document.getElementById('oc-topbar');
      if (topbar) topbar.style.display = '';
    }
    function toggleLayout() {
      const current = getLayout();
      const idx = LAYOUT_MODES.indexOf(current);
      const next = LAYOUT_MODES[(idx + 1) % LAYOUT_MODES.length];
      setLayout(next);
      applyLayout(next);
      if (!(window.hiveDisplayMode && window.hiveDisplayMode()) && typeof hiveSkinCoachRecordDensityChange === 'function') {
        hiveSkinCoachRecordDensityChange();
      }
    }
    // ── Theme dropdown (light/dark switch + View, Coach, Skins) ──
    // The glyph button toggles light/dark on its own and never opens this menu;
    // the adjacent chevron button (or ArrowDown on it) opens the menu. The menu
    // holds a single light/dark switch plus the View (experience), Coach and
    // Skins entries that used to be standalone nav chips.
    function hiveThemeMenuItems() {
      const menu = document.getElementById('oc-theme-menu');
      if (!menu) return [];
      // The light/dark row is a menuitemcheckbox so it can carry aria-checked;
      // include it in roving focus alongside the plain menuitems.
      return Array.from(menu.querySelectorAll('[role="menuitem"], [role="menuitemcheckbox"]')).filter(el => !el.hidden);
    }
    // The chevron button owns the menu popup affordances; the glyph button is
    // a plain action toggle and must not advertise a popup.
    function hiveSyncThemeMenuTrigger() {
      const menu = document.getElementById('oc-theme-menu');
      const btn = document.getElementById('oc-theme-menu-btn');
      if (menu && btn) btn.setAttribute('aria-expanded', menu.hidden ? 'false' : 'true');
    }
    // Reflect the current mode in the menu's single switch: checked means
    // light mode is on, and the label names the mode now in effect.
    function hiveSyncThemeModeSwitch(mode) {
      const row = document.getElementById('oc-theme-mode');
      const label = document.getElementById('oc-theme-mode-label');
      const light = mode === 'light';
      if (row) row.setAttribute('aria-checked', light ? 'true' : 'false');
      if (label) label.textContent = light ? 'Light mode' : 'Dark mode';
    }
    function openThemeMenu(focusWhich) {
      const menu = document.getElementById('oc-theme-menu');
      if (!menu) return;
      menu.hidden = false;
      hiveSyncThemeMenuTrigger();
      hiveSyncThemeModeSwitch(getLayout());
      const items = hiveThemeMenuItems();
      if (focusWhich && items.length) (focusWhich === 'last' ? items[items.length - 1] : items[0]).focus();
    }
    function closeThemeMenu(returnFocus) {
      const menu = document.getElementById('oc-theme-menu');
      if (!menu || menu.hidden) return;
      menu.hidden = true;
      // The skins list is this menu's submenu; any path that closes the parent
      // (chevron toggle, outside click, a skin action) must take it with it.
      if (typeof window.hiveSkinCloseMenu === 'function') window.hiveSkinCloseMenu();
      hiveSyncThemeMenuTrigger();
      if (returnFocus) {
        const btn = document.getElementById('oc-theme-menu-btn');
        if (btn) btn.focus();
      }
    }
    function toggleThemeMenu() {
      const menu = document.getElementById('oc-theme-menu');
      if (!menu) return;
      if (menu.hidden) openThemeMenu(null); else closeThemeMenu(false);
    }
    // Explicit theme choice from the dropdown. Same persisted mode and side
    // effects as the one-click toggle, so the two entry points cannot drift.
    // keepMenuOpen is set by the switch row so the user sees the state change
    // without the menu vanishing under the pointer.
    function hiveChooseLayout(mode, keepMenuOpen) {
      if (mode !== 'light' && mode !== 'dark') return;
      setLayout(mode);
      applyLayout(mode);
      if (!keepMenuOpen) closeThemeMenu(false);
      if (!(window.hiveDisplayMode && window.hiveDisplayMode()) && typeof hiveSkinCoachRecordDensityChange === 'function') {
        hiveSkinCoachRecordDensityChange();
      }
    }
    // The menu's single light/dark switch. It flips to the other mode through
    // the same persisted path as an explicit choice, but keeps the menu open so
    // the on/off state and label update in view.
    function hiveToggleThemeMode() {
      hiveChooseLayout(getLayout() === 'light' ? 'dark' : 'light', true);
    }
    (function installThemeMenu() {
      // Capture phase so the chevron can open the menu without also firing the
      // glyph's delegated toggleLayout action on the same click.
      document.addEventListener('click', function(e) {
        const wrap = document.getElementById('oc-theme-menu-wrap');
        const menu = document.getElementById('oc-theme-menu');
        if (!wrap || !menu) return;
        // The chevron opens or closes the menu whether it is currently open or
        // shut; it never falls through to a theme toggle.
        if (e.target.closest && e.target.closest('#oc-theme-menu-btn')) {
          e.preventDefault();
          e.stopPropagation();
          toggleThemeMenu();
          return;
        }
        if (menu.hidden) return;
        // The skins list is a submenu rendered outside the dropdown wrapper, so
        // a click in it must count as inside: opening it, or picking within it,
        // must not close the parent theme menu. A click that runs a skin action
        // (choose / Skin Studio / sign in) does leave the parent menu, matching
        // the pre-submenu behaviour.
        const skinMenu = document.getElementById('oc-skin-menu');
        const insideSkinMenu = !!(skinMenu && !skinMenu.hasAttribute('hidden') && skinMenu.contains(e.target));
        if (!wrap.contains(e.target) && !insideSkinMenu) { closeThemeMenu(false); return; }
        if (insideSkinMenu) {
          if (e.target.closest && e.target.closest('[data-action]')) closeThemeMenu(false);
          return;
        }
        // A click on the glyph button toggles the theme; close the menu so its
        // state does not outlive the action.
        if (e.target.closest && e.target.closest('#oc-theme-btn')) { closeThemeMenu(false); return; }
        // Choosing a one-shot menu item runs its action and closes the menu.
        // The light/dark switch (menuitemcheckbox) stays open on purpose. The
        // Skins row is excluded: it toggles the submenu and keeps this menu open.
        const item = e.target.closest && e.target.closest('#oc-theme-menu [role="menuitem"]');
        if (item && item.id !== 'oc-skin-btn') closeThemeMenu(false);
      }, true);
      document.addEventListener('keydown', function(e) {
        const menu = document.getElementById('oc-theme-menu');
        const btn = document.getElementById('oc-theme-menu-btn');
        if (!menu || !btn) return;
        if (e.target === btn && menu.hidden && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
          e.preventDefault();
          openThemeMenu(e.key === 'ArrowUp' ? 'last' : 'first');
          return;
        }
        // Escape unwinds the submenu first: the skin list closes, the theme menu
        // stays open for a second Escape. This must run before the focus guard
        // below, because focus may have moved into the skin list (outside the
        // theme menu's DOM).
        const skinMenu = document.getElementById('oc-skin-menu');
        const skinOpen = !!(skinMenu && !skinMenu.hasAttribute('hidden'));
        if (e.key === 'Escape' && skinOpen) {
          e.preventDefault();
          if (typeof window.hiveSkinCloseMenu === 'function') window.hiveSkinCloseMenu();
          return;
        }
        if (menu.hidden || (!menu.contains(document.activeElement) && document.activeElement !== btn)) return;
        if (e.key === 'Escape') { e.preventDefault(); closeThemeMenu(true); return; }
        if (e.key === 'Tab') { closeThemeMenu(false); return; }
        const items = hiveThemeMenuItems();
        if (!items.length) return;
        const idx = items.indexOf(document.activeElement);
        let next = -1;
        if (e.key === 'ArrowDown') next = (idx + 1) % items.length;
        else if (e.key === 'ArrowUp') next = idx <= 0 ? items.length - 1 : idx - 1;
        else if (e.key === 'Home') next = 0;
        else if (e.key === 'End') next = items.length - 1;
        if (next < 0) return;
        e.preventDefault();
        items[next].focus();
      });
    })();
    // Body scroll-lock while ANY modal overlay is open — otherwise wheel
    // scrolling leaks through the backdrop to the dashboard behind it. A
    // single observer covers every overlay (config, acmm, welcome, gh-auth,
    // hive-dialog, nous) and any added later; per-modal open/close handlers
    // no longer need to touch body.style.overflow.
    (function installModalScrollLock() {
      var OVERLAY_SELECTOR = '.config-overlay, .gh-auth-overlay, .cred-dialog-overlay, .hive-dialog-overlay, .nous-config-overlay, .acmm-dialog-overlay, .hive-chat-shortcuts, #oc-drawer-backdrop';
      function anyOverlayOpen() {
        var overlays = document.querySelectorAll(OVERLAY_SELECTOR);
        for (var i = 0; i < overlays.length; i++) {
          var el = overlays[i];
          if (el.classList.contains('hidden')) continue;
          // The mobile drawer backdrop is always display:block under 1024px and
          // animates on opacity, so display alone would read as permanently
          // open. It is open only while it carries .open.
          if (el.id === 'oc-drawer-backdrop') {
            if (el.classList.contains('open')) return true;
            continue;
          }
          var disp = el.style.display || getComputedStyle(el).display;
          if (disp !== 'none') return true;
        }
        return false;
      }
      // Toggle on BOTH the root and the body element (#7250):
      // `html { overflow-x: hidden }` makes the root the viewport scroll
      // container, so locking the body alone is a no-op and the page scrolls
      // behind the modal.
      function sync() {
        var open = anyOverlayOpen();
        document.documentElement.classList.toggle('modal-open', open);
        document.body.classList.toggle('modal-open', open);
        // Same hook wires the shared scroll affordance onto every modal
        // scroll region, static or injected later (nous/acmm bodies).
        if (typeof hiveModalScrollInit === 'function') {
          document.querySelectorAll('.modal-scroll:not([data-modal-scroll-wired])').forEach(hiveModalScrollInit);
        }
      }
      // Overlays created after startup (kbShowModal's #kb-modal-overlay, the
      // acmm dialog) are appended once and then toggled via style.display, so
      // they need their own attribute observers too — otherwise closing one
      // leaves body.modal-open stuck, and reopening it never re-locks (#4805).
      // Re-observing an already-observed node just replaces the registration,
      // so calling this on every childList mutation is safe.
      function observeOverlays() {
        document.querySelectorAll(OVERLAY_SELECTOR).forEach(function(el) {
          obs.observe(el, { attributes: true, attributeFilter: ['class', 'style'] });
        });
      }
      var obs = new MutationObserver(function(muts) {
        for (var i = 0; i < muts.length; i++) {
          if (muts[i].type === 'childList') { observeOverlays(); break; }
        }
        sync();
      });
      function start() {
        observeOverlays();
        // Catch overlays created later (e.g. acmm dialog appended on first open).
        obs.observe(document.body, { childList: true, subtree: false });
        sync();
      }
      if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', start);
      } else { queueMicrotask(start); }
    })();

    const OC_TOPBAR_HEIGHT = 64;
