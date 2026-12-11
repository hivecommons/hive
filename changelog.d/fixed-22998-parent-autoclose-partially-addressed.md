Fix parent-autoclose to never auto-close a parent wearing `hive/partially-addressed`
or an RFC/proposal umbrella (labels: `proposal`, `kind/proposal`, `rfc`, `kind/design`),
regardless of the `parent_autoclose` policy setting (hivecommons/hive#22998).

Previously, an umbrella issue carrying `hive/partially-addressed` could be silently
closed with "All children delivered" when its tracked children merged, even though
most of the RFC scope remained unimplemented. Now such parents are always exempt
from auto-close and remain open for a maintainer to review the remainder.