// ── View level before the first paint ───────────────────────────────
// The view level (beginner, intermediate, advanced) and the hive's level
// decide which controls show (js/experience.js, css/experience.css). They
// are only known once the first status frame arrives, which on a busy hive
// takes tens of seconds; until then the page stood at level 1 and the
// beginner view whoever was looking (hivecommons/hive#27779). This puts the
// answer of the last visit on the document before anything is drawn. The
// first status frame confirms or corrects it.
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
