// Experience tier pre-paint step (hivecommons/hive#27779). Runs
// synchronously at the top of the document body, before any dashboard
// markup is parsed, like the skins pre-paint step beside it: the tier every
// hive this browser visited agrees on is on <html> when the first frame
// paints, so css/experience.css can gate the tier-tagged controls at
// render time and a control above the tier never shows first and hides
// again when the first status frame arrives.
//
// The per-hive tier key (hive.experience.tier.<hive id>, written by
// js/experience.js) needs the hive id, which the first status frame
// brings — and on a hive that is still starting that frame can be half a
// minute away. A browser whose hives sit at different tiers, or that never
// picked a tier, paints ungated and the first status frame settles it, as
// before. The layer's own pass (js/experience.js hiveExperienceApplyClasses)
// replaces the class when the frame arrives; this step only reads.
(function () {
  var TIERS = { beginner: 0, intermediate: 1, advanced: 2 };
  var seen = {};
  var count = 0;
  try {
    for (var i = 0; i < localStorage.length; i++) {
      var key = localStorage.key(i);
      var hit = key ? /^hive\.experience\.tier\.(.+)$/.exec(key) : null;
      if (!hit) continue;
      var raw = localStorage.getItem(key);
      // An unknown value ranks as beginner, as everywhere else.
      seen[Object.prototype.hasOwnProperty.call(TIERS, raw) ? raw : 'beginner'] = true;
      count++;
    }
  } catch (e) { return; }
  var only = Object.keys(seen);
  if (!count || only.length !== 1) return;
  var tier = only[0];
  var targets = [document.documentElement, document.body];
  for (var t = 0; t < targets.length; t++) {
    var el = targets[t];
    if (!el || !el.classList) continue;
    el.classList.add('xp-tier-' + tier);
    el.setAttribute('data-xp-tier', tier);
  }
})();
