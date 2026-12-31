#!/usr/bin/env python3
"""Tests of docs-line-breaks.py. Run: python3 .github/scripts/test-docs-line-breaks.py"""
import importlib.util
import os
import subprocess
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
spec = importlib.util.spec_from_file_location("docs_line_breaks", os.path.join(HERE, "docs-line-breaks.py"))
tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tool)

FILLER = "This sentence only makes the paragraph long enough to be broken into lines by the tool. " * 3


class BreakLine(unittest.TestCase):
    def test_breaks_after_each_sentence_and_keeps_the_text(self):
        line = "One is here. **Two is bold.** Three (it ends in brackets.) Four; five."
        got = tool.break_line(line)
        self.assertEqual(got, ["One is here.", "**Two is bold.**", "Three (it ends in brackets.)", "Four;", "five."])
        self.assertEqual(" ".join(got), line)

    def test_continuation_stays_inside_the_list_item_or_quote(self):
        self.assertEqual(tool.break_line("  - One. Two."), ["  - One.", "    Two."])
        self.assertEqual(tool.break_line("12. One. Two."), ["12. One.", "    Two."])
        self.assertEqual(tool.break_line("> One. Two."), ["> One.", "> Two."])

    def test_leaves_code_links_and_abbreviations_whole(self):
        for line in ("See `a. b; c` here", "See [One. Two](x.md) here", "Some, e.g. this one"):
            self.assertEqual(tool.break_line(line), [line])

    def test_never_starts_a_line_with_block_syntax(self):
        for line in ("One. - two", "One. 2) two", "One. # two", "One. > two", "One. | two", "One. <b>two</b>"):
            self.assertEqual(tool.break_line(line), [line])

    def test_leaves_tables_headings_and_code_fences(self):
        for line in ("| One. Two. |", "## One. Two."):
            self.assertEqual(tool.break_line(line), [line])
        fenced = "```\n" + FILLER + "\n```"
        self.assertEqual(tool.break_text(fenced), fenced)

    def test_breaking_twice_changes_nothing_more(self):
        once = tool.break_text("- " + FILLER)
        self.assertGreater(once.count("\n"), 1)
        self.assertEqual(tool.break_text(once), once)


class Check(unittest.TestCase):
    def test_reports_a_long_paragraph_line_and_a_long_row(self):
        text = FILLER * 3 + "\n| " + "x" * tool.TABLE_ROW_MAX + " |"
        self.assertEqual([p.split(":")[1] for p in tool.problems("a.md", text)], ["1", "2"])

    def test_inventory_rejects_copy_tables_and_multiple_labels_on_one_line(self):
        text = (
            "## Totals\n"
            "| | Before | After |\n"
            "|---|---:|---:|\n"
            "| Total | 2 | 1 |\n"
            "## Settings\n"
            "| Label | Help text |\n"
            "### Merge train\n"
            "- **After** — *Next to merge* / *In merge queue*\n"
            "- **Before** — *Merge gate* (from `builder`)\n"
            "  *Merge train* (from [the old view](old.md))\n"
        )
        problems = list(tool.problems(tool.COPY_INVENTORY, text))
        self.assertEqual(len(problems), 2)
        self.assertIn(":6: use a component heading", problems[0])
        self.assertIn(":8: put each emphasized copy label", problems[1])
        self.assertEqual(list(tool.problems("other.md", text)), [])

    def test_the_pages_pass(self):
        for page in tool.PAGES:
            self.assertEqual(list(tool.problems(page, tool.read(os.path.join(ROOT, page)))), [])


class Merge(unittest.TestCase):
    """Two branches edit different sentences of one long line."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(tmp.name)
        self.page = tool.PAGES[0]
        os.makedirs(os.path.dirname(self.page))
        self.git("init", "-q", "-b", "base")
        self.commit("Alpha is first. " + FILLER + "Omega is last.\n")

    def git(self, *args, ok=True):
        return subprocess.run(
            ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
             "-c", "core.hooksPath=/dev/null", *args], check=ok, capture_output=True, text=True)

    def commit(self, text):
        tool.write(self.page, text)
        self.git("add", ".")
        self.git("commit", "-q", "-m", "change")

    def conflict(self, ours, theirs):
        self.git("checkout", "-q", "-b", "ours")
        self.commit(ours)
        self.git("checkout", "-q", "-b", "theirs", "base")
        self.commit(theirs)
        self.git("checkout", "-q", "ours")
        self.assertNotEqual(self.git("merge", "theirs", ok=False).returncode, 0, "git merged the long line by itself")

    def test_edits_of_different_sentences_merge_and_are_staged(self):
        self.conflict("Alpha is changed. " + FILLER + "Omega is last.\n",
                      "Alpha is first. " + FILLER + "Omega is changed.\n")
        self.assertEqual(tool.main(["--merge"]), 0)
        self.assertEqual(self.git("ls-files", "-u").stdout, "")
        text = tool.read(self.page)
        self.assertIn("Alpha is changed.\n", text)
        self.assertIn("Omega is changed.\n", text)
        self.assertNotIn("<<<<<<<", text)

    def test_edits_of_the_same_sentence_stay_a_conflict(self):
        self.conflict("Alpha is ours. " + FILLER + "Omega is last.\n",
                      "Alpha is theirs. " + FILLER + "Omega is last.\n")
        self.assertEqual(tool.main(["--merge"]), 1)
        self.assertIn(self.page, self.git("ls-files", "-u").stdout)
        self.assertIn("<<<<<<<", tool.read(self.page))


if __name__ == "__main__":
    unittest.main()
