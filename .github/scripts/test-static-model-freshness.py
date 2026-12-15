#!/usr/bin/env python3
"""Hermetic tests for check-static-model-freshness.py's weekly report (#23822).

No network: the catalog, the npm versions and every "checkout" are fixtures
built in temp directories. The workflow contract at the bottom keeps the report
on the default branch as well as v5, so a hardcoded checkout cannot freeze the
report on an old release line again.

    python3 .github/scripts/test-static-model-freshness.py
"""

import importlib.util
import json
import os
import pathlib
import tempfile
import unittest
from unittest import mock

HERE = pathlib.Path(__file__).resolve().parent
SCRIPT = HERE / "check-static-model-freshness.py"
WORKFLOW = HERE.parent / "workflows" / "static-model-freshness.yml"

spec = importlib.util.spec_from_file_location("freshness", SCRIPT)
freshness = importlib.util.module_from_spec(spec)
spec.loader.exec_module(freshness)

CATALOG = [
    {"id": "deepseek/deepseek-v4.1-flash"},
    {"id": "anthropic/claude-sonnet-5.5"},
    {"id": "openai/gpt-5.4"},
    {"id": "openai/gpt-6.2-astra"},
    {"id": "google/gemini-3.8-flash"},
]

# Lists that match CATALOG: one id per family, plus CLI aliases that must be
# skipped. gpt-6.2-astra is the newest of its line here.
CLEAN_GO = """package dashboard

var claudeStaticModels = []string{
\t"claude-sonnet-5.5",
}

var copilotStaticModels = []string{
\t"gpt-5.4",
}

var codexStaticModels = []string{
\t"gpt-6.2-astra",
}

var geminiStaticModels = []string{
\t"gemini-3.8-flash",
\t"auto",
\t"pro",
}
"""

# Hints only: o3 has no OpenRouter entry, and the catalog carries a newer
# Astra than the Codex list does. Neither can be confirmed without the CLI's
# own catalog, so neither counts as drift (#23822).
HINT_GO = CLEAN_GO.replace('\t"gpt-5.4",', '\t"gpt-5.4",\n\t"o3",')

# A verified gap: the curated OpenRouter suggestion is missing from the
# catalog hive fetched, which is the source of truth for an OpenRouter id.
MISSING_SUGGESTION_OR_GO = """package openrouter

const DefaultModel = "deepseek/deepseek-v4.1-flash"

var SuggestedModels = []SuggestedModel{
\t{ID: "deepseek/deepseek-v5-retired", Label: "Retired"},
}
"""

NEWER_CATALOG = CATALOG + [{"id": "openai/gpt-6.3-astra"}]
OPENROUTER_GO = """package openrouter

const DefaultModel = "deepseek/deepseek-v4.1-flash"

var SuggestedModels = []SuggestedModel{
\t{ID: "deepseek/deepseek-v4.1-flash", Label: "DeepSeek V4.1 Flash"},
}
"""


def write_tree(root, cli_go, or_go=OPENROUTER_GO):
    cli_path = os.path.join(root, freshness.CLI_MODELS_GO)
    os.makedirs(os.path.dirname(cli_path), exist_ok=True)
    with open(cli_path, "w", encoding="utf-8") as f:
        f.write(cli_go)
    if or_go is not None:
        or_path = os.path.join(root, freshness.OPENROUTER_GO)
        os.makedirs(os.path.dirname(or_path), exist_ok=True)
        with open(or_path, "w", encoding="utf-8") as f:
            f.write(or_go)


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="static-freshness-test-")
        self.addCleanup(self.tmp.cleanup)

    def tree(self, name, cli_go, or_go=OPENROUTER_GO):
        root = os.path.join(self.tmp.name, name)
        write_tree(root, cli_go, or_go)
        return root


class Parsing(Base):
    def test_go_string_list_ignores_comments_and_siblings(self):
        src = 'var a = []string{\n\t"x", // note\n\t"y",\n}\nvar b = []string{"z"}\n'
        self.assertEqual(freshness.go_string_list(src, "a"), ["x", "y"])
        self.assertEqual(freshness.go_string_list(src, "b"), [])

    def test_openrouter_suggestions_parses_curated_ids(self):
        ids, default = freshness.openrouter_suggestions(OPENROUTER_GO)
        self.assertEqual(ids, ["deepseek/deepseek-v4.1-flash"])
        self.assertEqual(default, "deepseek/deepseek-v4.1-flash")

    def test_norm_unifies_dots_dates_and_provider_prefix(self):
        self.assertEqual(freshness.norm("openai/gpt-6.3-astra"), "gpt-6-3-astra")
        self.assertEqual(freshness.norm("claude-sonnet-5-5-20260101"), "claude-sonnet-5-5")
        self.assertEqual(freshness.norm("google/gemini-3.8-flash:free"), "gemini-3-8-flash")

    def test_family_separates_variant_tails(self):
        self.assertEqual(freshness.family("gemini-2-5-flash"), (("gemini", "flash"), (2, 5)))
        self.assertEqual(freshness.family("gemini-2-5-flash-lite"), (("gemini", "flash-lite"), (2, 5)))
        self.assertNotEqual(freshness.family("gemini-2-5-flash")[0],
                            freshness.family("gemini-2-5-flash-lite")[0])

    def test_compare_list_finds_only_a_newer_same_family(self):
        by_vendor = freshness.index_catalog(NEWER_CATALOG)
        not_found, newer = freshness.compare_list(["gpt-6.2-astra"], "openai", by_vendor)
        self.assertEqual(not_found, [])
        self.assertEqual(newer, {("openai", "gpt-6-3-astra")})

    def test_compare_list_keeps_verified_cli_only_ids_quiet(self):
        by_vendor = freshness.index_catalog(CATALOG)
        not_found, _ = freshness.compare_list(["codex-auto-review"], "openai", by_vendor)
        self.assertEqual(not_found, [])


class ReportForRoot(Base):
    def test_clean_line_has_no_sections(self):
        root = self.tree("clean", CLEAN_GO)
        drift, sections = freshness.report_for_root(root, CATALOG)
        self.assertFalse(drift)
        self.assertEqual(sections, [])

    def test_unverified_hints_are_reported_but_do_not_set_drift(self):
        root = self.tree("hints", HINT_GO)
        drift, sections = freshness.report_for_root(root, NEWER_CATALOG)
        text = "\n".join(sections)
        self.assertFalse(drift, "an OpenRouter hint is not verified CLI support")
        self.assertIn(freshness.REPORT_HINTS_HEADING, text)
        self.assertIn("copilotStaticModels", text)
        self.assertIn("`o3`", text)
        self.assertIn("codexStaticModels", text)
        self.assertIn("`openai/gpt-6-3-astra`", text)
        # Bare CLI aliases are the CLI's own, never compared.
        for alias in ("`auto`", "`pro`"):
            self.assertNotIn(alias, text)

    def test_missing_curated_openrouter_suggestion_is_verified_drift(self):
        root = self.tree("verified", CLEAN_GO, or_go=MISSING_SUGGESTION_OR_GO)
        drift, sections = freshness.report_for_root(root, CATALOG)
        text = "\n".join(sections)
        self.assertTrue(drift, "an OpenRouter id missing from OpenRouter is verified drift")
        self.assertIn("OpenRouter suggestions no longer in the catalog", text)
        self.assertIn("deepseek/deepseek-v5-retired", text)
        self.assertNotIn(freshness.REPORT_HINTS_HEADING, text)

    def test_unparseable_list_is_verified_drift(self):
        root = self.tree("empty-list", CLEAN_GO.replace("\t\"gpt-5.4\",\n", ""))
        drift, sections = freshness.report_for_root(root, CATALOG)
        self.assertTrue(drift)
        self.assertIn("could not be parsed", "\n".join(sections))

    def test_missing_openrouter_source_skips_suggestions_without_failing(self):
        root = self.tree("no-crux", CLEAN_GO, or_go=None)
        drift, sections = freshness.report_for_root(root, CATALOG)
        self.assertFalse(drift)
        self.assertNotIn("OpenRouter suggestions", "\n".join(sections))

    def test_missing_cli_models_is_reported_as_drift(self):
        root = os.path.join(self.tmp.name, "empty")
        os.makedirs(root)
        drift, sections = freshness.report_for_root(root, CATALOG)
        self.assertTrue(drift, "a checker that cannot read the list did not run")
        self.assertIn(freshness.CLI_MODELS_GO, sections[0])


class RenderReport(Base):
    def test_single_root_keeps_the_legacy_shape(self):
        root = self.tree("one", CLEAN_GO)
        drift, text = freshness.render_report([("", root)], CATALOG, "", ["- claude: `x` latest `1`"])
        self.assertFalse(drift)
        self.assertTrue(text.startswith("## Static model list freshness"))
        self.assertNotIn("####", text)
        self.assertIn("### CLI releases (npm, for context)", text)
        self.assertIn("### Not checked", text)

    def test_each_release_line_gets_its_own_section(self):
        clean = self.tree("v6", CLEAN_GO)
        drift = self.tree("v5", CLEAN_GO, or_go=MISSING_SUGGESTION_OR_GO)
        got_drift, text = freshness.render_report(
            [("v5", drift), ("v6", clean)], CATALOG, "", ["- claude: `x` latest `1`"])
        self.assertTrue(got_drift)
        self.assertIn("## Static model list freshness (v5, v6)", text)
        self.assertIn("### v5\n\n#### OpenRouter suggestions no longer in the catalog", text)
        self.assertIn("### v6\n\n" + freshness.REPORT_CLEAN, text)

    def test_hints_only_is_not_drift_and_is_labelled_non_actionable(self):
        hints = self.tree("hints", HINT_GO)
        clean = self.tree("clean", CLEAN_GO)
        got_drift, text = freshness.render_report(
            [("v5", hints), ("v6", clean)], NEWER_CATALOG, "", [])
        self.assertFalse(got_drift)
        self.assertIn("### v5\n\n" + freshness.REPORT_CLEAN, text)
        self.assertIn(freshness.REPORT_HINTS_HEADING, text)

    def test_all_clean_is_no_drift(self):
        one = self.tree("a", CLEAN_GO)
        two = self.tree("b", CLEAN_GO)
        drift, _ = freshness.render_report([("v5", one), ("v6", two)], CATALOG, "", [])
        self.assertFalse(drift)

    def test_unavailable_catalog_is_reported_once(self):
        root = self.tree("x", CLEAN_GO)
        _, text = freshness.render_report(
            [("v5", root), ("v6", root)], [],
            "### OpenRouter catalog unavailable\n\nboom", [])
        self.assertEqual(text.count("OpenRouter catalog unavailable"), 1)


class Sources(Base):
    def test_parse_roots_defaults_to_the_working_tree(self):
        self.assertEqual(freshness.parse_roots(None), [("", ".")])

    def test_parse_roots_accepts_labelled_and_bare_values(self):
        self.assertEqual(freshness.parse_roots(["v5=/tmp/a", "/tmp/b"]),
                         [("v5", "/tmp/a"), ("", "/tmp/b")])

    def test_fetch_catalog_reads_a_file(self):
        path = os.path.join(self.tmp.name, "catalog.json")
        with open(path, "w", encoding="utf-8") as f:
            json.dump({"data": CATALOG}, f)
        catalog, unavailable = freshness.fetch_catalog(path)
        self.assertEqual(catalog, CATALOG)
        self.assertEqual(unavailable, "")

    def test_fetch_catalog_reports_a_bad_file_instead_of_raising(self):
        catalog, unavailable = freshness.fetch_catalog(os.path.join(self.tmp.name, "missing.json"))
        self.assertEqual(catalog, [])
        self.assertIn("OpenRouter catalog unavailable", unavailable)

    def test_npm_releases_survives_a_failed_lookup(self):
        def fake(url):
            if "claude-code" in url:
                raise OSError("no network")
            return {"version": "9.9.9"}
        with mock.patch.object(freshness, "fetch_json", fake):
            versions = freshness.npm_releases()
        self.assertIn("claude: `@anthropic-ai/claude-code` lookup failed", versions[0])
        self.assertTrue(all("latest `9.9.9`" in v for v in versions[1:]))


class WorkflowContract(unittest.TestCase):
    """The scheduled run must cover the default branch, not only v5."""

    def setUp(self):
        self.text = WORKFLOW.read_text(encoding="utf-8")

    def test_report_follows_the_default_branch(self):
        self.assertIn("github.event.repository.default_branch", self.text)
        self.assertIn("--report-root", self.text)

    def test_checkout_is_not_pinned_to_one_release_line(self):
        self.assertNotIn("ref: v5", self.text)
        self.assertIn("EXTRA_REPORT_BRANCH: v5", self.text)

    def test_issue_job_does_not_run_on_pull_requests(self):
        self.assertIn("\n  pull_request:", self.text)
        self.assertIn("if: github.event_name != 'pull_request'", self.text)
        self.assertIn(".github/scripts/test-static-model-freshness.py", self.text)

    def test_schedule_is_kept(self):
        self.assertIn("- cron: '17 7 * * 1'", self.text)


if __name__ == "__main__":
    unittest.main()
