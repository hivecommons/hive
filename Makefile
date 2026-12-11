.PHONY: quota-report dashboard-gen dashboard-gen-check skin-schema skin-schema-check skin-shots-css skin-shots-css-check

quota-report:
	bash src/scripts/gh-quota-report.sh

# Regenerate src/pkg/dashboard/static/index.html from the per-area sources in
# src/pkg/dashboard/static-src/ (see src/docs/dashboard-source-layout.md).
dashboard-gen:
	cd src && go generate ./pkg/dashboard/webstatic/

# Fail if the committed index.html is stale relative to static-src/.
dashboard-gen-check:
	cd src && go run ./pkg/dashboard/webstatic/gen -src pkg/dashboard/static-src -out pkg/dashboard/static/index.html -check

# Regenerate src/pkg/dashboard/skin/skin.schema.json from the skin Go types.
skin-schema:
	cd src && go generate ./pkg/dashboard/skin/

# Fail if the committed skin.schema.json is stale (TestSchemaFileIsGenerated
# runs the same check in CI).
skin-schema-check:
	cd src/pkg/dashboard/skin && go run ./gen -check

# Regenerate the built-in skin CSS sidecars the Dashboard Mobile Shots
# workflow loads over file:// (src/pkg/dashboard/webstatic/testdata/skins).
skin-shots-css:
	cd src && go run ./pkg/dashboard/skin/gencss -out pkg/dashboard/webstatic/testdata/skins

# Fail if the committed sidecars are stale (TestCommittedSidecarsAreGenerated
# runs the same check in CI).
skin-shots-css-check:
	cd src && go run ./pkg/dashboard/skin/gencss -check -out pkg/dashboard/webstatic/testdata/skins
