// Apply the layout before the first paint. Only body classes are set here:
// the .layout-toggle buttons do not exist yet, and applyLayout() (main script)
// writes their labels.
// Special views, all from the address, none of which grants anything:
// ?kiosk=1 (#15594) an unattended display: no chrome, only the activity
//   monitor, no dialogs, nothing written to localStorage; sound is on unless
//   &sound=off.
// ?popout=1 (#15829) the same layout for a second monitor, attended: the
//   cursor, the settings gear and preferences work.
// ?display=1 (#15925) an attended wall screen: no row actions, layout and
//   theme are not stored; kiosk wins over it. Only with it (#15931):
//   density=tv is the larger wall layout, shift=1 the OLED burn-in shift.
// Pop-out and display also set body.ham-chromeless (css/popout.css).
(function(){
  var kiosk=false, popout=false, display=false, view='', sound=true, density='', shift=false;
  try { var u=new URL(window.location.href); kiosk=u.searchParams.get('kiosk')==='1'; view=u.searchParams.get('view'); popout=u.searchParams.get('popout')==='1'; display=u.searchParams.get('display')==='1'; density=u.searchParams.get('density')==='tv'?'tv':''; shift=u.searchParams.get('shift')==='1'; sound=new URL(window.location.href).searchParams.get('sound')!=='off'; } catch(e) {}
  // Code activity is the sole opt-in code display (#16477); view=matrix is a
  // deprecated alias so saved Matrix display URLs open the reader.
  window.HIVE_READER = kiosk && (view === 'reader' || view === 'matrix');
  if(window.HIVE_READER){
    document.body.classList.add('reader-mode');
    document.addEventListener('DOMContentLoaded', function(){ typeof hiveReaderStart === 'function' && hiveReaderStart(); });
  }
  window.HIVE_KIOSK=kiosk;
  window.HIVE_POPOUT=popout&&!kiosk;
  window.HIVE_DISPLAY=display&&!kiosk;
  window.HIVE_DISPLAY_DENSITY=window.HIVE_DISPLAY?density:'';
  window.HIVE_DISPLAY_SHIFT=window.HIVE_DISPLAY&&shift;
  window.HIVE_KIOSK_SOUND=kiosk&&sound;
  // Kiosk call-to-action badge (#16236): shown in every kiosk view unless
  // the URL says `cta=off`; never in the operator dashboard, pop-out or
  // display mode. Pure so pkg/dashboard/kiosk_cta.test.js can run it.
  window.hiveKioskCTAOn=function(href){
    try { var q=new URL(href).searchParams; return q.get('kiosk')==='1' && q.get('cta')!=='off'; } catch(e) { return false; }
  };
  if(window.hiveKioskCTAOn(window.location.href)) document.body.classList.add('kiosk-cta-on');
  window.hiveKioskMode=function(){ return !!window.HIVE_KIOSK; };
  window.hivePopoutMode=function(){ return !!window.HIVE_POPOUT; };
  window.hiveDisplayMode=function(){ return !!window.HIVE_DISPLAY; };
  window.hiveKioskSoundOn=function(){ return !!window.HIVE_KIOSK_SOUND; };
  if(kiosk){
    document.body.classList.add('kiosk-mode');
  }else if(window.HIVE_POPOUT){
    document.body.classList.add('popout-mode');
    document.body.classList.add('ham-chromeless');
  }
  if(kiosk||window.HIVE_POPOUT){
    if(!location.hash) history.replaceState(null,'',location.pathname+location.search+'#section-activity-monitor-section');
  }
  if(window.HIVE_DISPLAY){
    document.body.classList.add('display-mode');
    document.body.classList.add('ham-chromeless');
    if(window.HIVE_DISPLAY_DENSITY==='tv') document.body.classList.add('display-density-tv');
    if(window.HIVE_DISPLAY_SHIFT) document.body.classList.add('display-shift');
    if(!location.hash) history.replaceState(null,'',location.pathname+location.search+'#section-activity-monitor-section');
  }
})();
(function(){
  var m=localStorage.getItem('hive-layout-mode');
  if(m==='openclaw')m='light';
  if(m==='classic')m='dark';
  // A kiosk (#15594) is a broadcast surface with no operator to flip the
  // toggle; it always renders dark unless the URL says otherwise.
  if(window.HIVE_KIOSK){ var kt=null; try { kt=new URL(window.location.href).searchParams.get('theme'); } catch(e) {} m=(kt==='light')?'light':'dark'; }
  if(!m)m='light';
  if(m==='light'){document.body.classList.add('light-mode')}
  document.addEventListener('DOMContentLoaded', function(){
    if (typeof applyLayout === 'function' && typeof getLayout === 'function') {
      applyLayout(getLayout());
    }
  });
})();
(function(){
  var STYLE_SCOPE = 'dashboard';
  var STYLE_ROOT_ID = 'hive-dashboard-root';
  function currentStyleSrc(){
    try { return new URL(window.location.href).searchParams.get('style') || ''; } catch(e) { return ''; }
  }
  function styleLabel(src){
    var parts=String(src||'').split('@')[0].split('/');
    return parts.length>=2?(parts[0]+'/'+parts[1]):'custom';
  }
  function styleURLWithHash(hash){
    try {
      var u=new URL(window.location.href);
      return u.pathname+u.search+(hash||'');
    } catch(e) { return (hash || location.pathname); }
  }
  window.hiveURLWithHash = styleURLWithHash;
  window.clearDashboardCustomStyleParam = function(){
    try {
      var u=new URL(window.location.href);
      u.searchParams.delete('style');
      history.replaceState(null,'',u.pathname+(u.searchParams.toString()?('?'+u.searchParams.toString()):'')+u.hash);
    } catch(e) {}
    window.HIVE_DASHBOARD_CUSTOM_STYLE_SRC='';
    var link=document.getElementById('dashboard-custom-style-link');
    if(link)link.remove();
    var note=document.getElementById('dashboard-custom-style-note');
    if(note)note.style.display='none';
    var root=document.getElementById(STYLE_ROOT_ID);
    if(root)root.classList.remove('custom-style-active');
  };
  window.showDashboardCustomStyleNotice = function(ok){
    var note=document.getElementById('dashboard-custom-style-note');
    if(!note)return;
    var src=window.HIVE_DASHBOARD_CUSTOM_STYLE_SRC||currentStyleSrc();
    var dropped=parseInt(window.HIVE_DASHBOARD_CUSTOM_STYLE_DROPPED||'0',10)||0;
    note.classList.toggle('warn', !ok);
    note.title=ok?(dropped>0?('Custom style active: '+src+' — '+dropped+' rules removed by sanitizer'):'Custom style active: '+src+' — remove ?style= to reset'):'Custom style could not be loaded — using default dashboard styles';
    note.textContent=ok?(dropped>0?('Custom style: '+styleLabel(src)+' ('+dropped+' removed)'):'Custom style: '+styleLabel(src)):'Custom style failed';
    var btn=document.createElement('button');
    btn.type='button';
    btn.textContent='×';
    btn.setAttribute('aria-label', ok?'Remove custom style':'Dismiss');
    btn.onclick=ok?window.clearDashboardCustomStyleParam:function(){note.style.display='none';};
    note.appendChild(btn);
    note.style.display='inline-flex';
    if(typeof showToast==='function')showToast(ok?'Custom style active: '+styleLabel(src):'Custom style could not be loaded — using default dashboard styles', ok?'info':'error');
  };
  var src=currentStyleSrc();
  if(src){
    window.HIVE_DASHBOARD_CUSTOM_STYLE_SRC=src;
    var styleState='pending';
    function renderStyleState(){
      var root=document.getElementById(STYLE_ROOT_ID);
      if(styleState==='loaded'){
        if(root)root.classList.add('custom-style-active');
        window.showDashboardCustomStyleNotice(true);
      }else if(styleState==='failed'){
        if(root)root.classList.remove('custom-style-active');
        window.showDashboardCustomStyleNotice(false);
      }
    }
    var link=document.createElement('link');
    link.id='dashboard-custom-style-link';
    link.rel='stylesheet';
    link.href='/api/style?src='+encodeURIComponent(src)+'&scope='+encodeURIComponent(STYLE_SCOPE);
    link.onload=function(){
      styleState='loaded';
      fetch('/api/style?src='+encodeURIComponent(src)+'&scope='+encodeURIComponent(STYLE_SCOPE)+'&report=1',{cache:'no-store'})
        .then(function(r){return r.ok?r.json():null;})
        .then(function(j){window.HIVE_DASHBOARD_CUSTOM_STYLE_DROPPED=(j&&j.report&&j.report.dropped)||0;renderStyleState();})
        .catch(function(){renderStyleState();});
    };
    link.onerror=function(){ styleState='failed'; renderStyleState(); };
    document.head.appendChild(link);
    document.addEventListener('DOMContentLoaded', renderStyleState);
  }
})();
