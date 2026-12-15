import unittest
from unittest.mock import patch

import semgrep_review as review


class SemgrepReviewTests(unittest.TestCase):
    def test_missing_tracked_source_is_not_a_clean_scan(self):
        with patch.object(review, "git", return_value=b"internal/absent.go\0"):
            with self.assertRaisesRegex(SystemExit, "absent.go"):
                review.current()

    def test_tests_are_explicit_and_bundles_are_excluded(self):
        self.assertEqual(review.group("cmd/tool/main.go"), "go")
        self.assertEqual(review.group("cmd/tool/main_test.go"), "test")
        self.assertEqual(review.group("internal/controlplane/web/src/page.jsx"), "web")
        self.assertIsNone(review.group("internal/controlplane/web/dist/page.js"))
        self.assertIsNone(review.group(".github/site/site.test.js"))

    def test_history_preserves_unusual_names_and_only_reports_reductions(self):
        path = "internal/ação\tfile.go"
        raw = f"@abc\0\n:100644 100644 aaa bbb M\0{path}\0".encode()

        def scan(name, paths, cwd):
            self.assertEqual(name, "go")
            self.assertEqual(paths, ["aaa.go", "bbb.go"])
            return [{"path": "aaa.go", "check_id": "old"},
                    {"path": "bbb.go", "check_id": "new"}]

        with patch.object(review, "git", return_value=raw), \
                patch.object(review, "scan", scan), \
                patch.object(review.subprocess, "Popen") as process:
            proc = process.return_value.__enter__.return_value
            proc.returncode = 0
            proc.stdout.readline.side_effect = [b"aaa blob 1", b"bbb blob 1"]
            proc.stdout.read.side_effect = [b"a", b"\n", b"b", b"\n"]
            self.assertEqual(review.comparisons("HEAD")["reductions"], [
                dict(commit="abc", path=path, rule="old", before=1, after=0)
            ])
