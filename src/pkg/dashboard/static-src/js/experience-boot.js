// ── View level before the first paint ───────────────────────────────
// The view level and the hive's level decide which controls show
// (js/experience.js) and are only known with the first status frame. Until
// then the answer of the last visit stands (hivecommons/hive#27779).
(function() {
  var last = hivePrefs.get('hive.dashboard.experienceLast', null);
  if (!last || typeof last !== 'object' || last.v !== 1) return;
  var tiers = ['beginner', 'intermediate', 'advanced'];
  var level = parseInt(last.level, 10);
  if (tiers.indexOf(last.tier) < 0 || !(level >= 1 && level <= 6)) return;
  var root = document.documentElement;
  root.classList.add('xp-l' + level, 'xp-tier-' + last.tier);
  root.setAttribute('data-xp-level', String(level));
  root.setAttribute('data-xp-tier', last.tier);
})();
