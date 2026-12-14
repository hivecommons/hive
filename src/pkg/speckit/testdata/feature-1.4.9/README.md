# Spec Kit v1.4.9 fixtures

These fixtures mirror the project state github/spec-kit v1.4.9
(https://github.com/github/spec-kit/releases/tag/v1.4.9) itself documents
and resolves; the specify CLI has no status verb for SDD artifacts, so this
is the engine's contract surface:

- `feature.json` is the active-feature state file
  `.specify/feature.json` (scripts/python/common.py
  read_feature_json_feature_directory; docs/quickstart.md "Context
  Awareness"): `{"feature_directory": "specs/001-photo-albums"}`.
- `001-photo-albums/` is a feature directory under `specs/`
  (scripts/python/create_new_feature.py: sequential `<number>-<name>`
  scheme).
- `001-photo-albums/spec.md` follows the spec template
  (templates/spec-template.md): frontmatter plus the requirements the
  `/speckit.specify` command writes.
- `001-photo-albums/tasks.md` follows the tasks template
  (templates/tasks-template.md): frontmatter, `## Phase N:` headings and
  tracked checkbox tasks `- [ ] T001 [P] [US1] Description`, with the
  `(depends on T004)` annotation the template documents. One task is
  checked to show the state the parser must ignore (checkbox state is
  implementation progress, not plan completeness).

The spec body text is the README example from
https://github.com/github/spec-kit (the photo-albums walkthrough), so the
fixture stays recognizable as Spec Kit's own example rather than an invented
one.
