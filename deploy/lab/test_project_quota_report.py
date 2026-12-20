import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from project_quota_report import verify_project_hard_limit


HEADER = (
    "Project,BlockStatus,FileStatus,BlockUsed,BlockSoftLimit,BlockHardLimit,"
    "BlockGrace,FileUsed,FileSoftLimit,FileHardLimit,FileGrace\n"
)
PROJECT = "#1000000000"


class ProjectQuotaReportTests(unittest.TestCase):
    def test_exact_project_hard_limit(self):
        report = HEADER + f"{PROJECT},ok,ok,700,0,1024,,1,0,0,\n"
        self.assertEqual(1024, verify_project_hard_limit(report, "1000000000", 1024))

    def test_wrong_hard_limit_is_rejected(self):
        report = HEADER + f"{PROJECT},ok,ok,700,0,2048,,1,0,0,\n"
        with self.assertRaisesRegex(ValueError, "expected 1024 KiB"):
            verify_project_hard_limit(report, "1000000000", 1024)

    def test_missing_project_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "returned 0 records"):
            verify_project_hard_limit(HEADER, "1000000000", 1024)

    def test_duplicate_project_is_rejected(self):
        row = f"{PROJECT},ok,ok,700,0,1024,,1,0,0,\n"
        with self.assertRaisesRegex(ValueError, "returned 2 records"):
            verify_project_hard_limit(HEADER + row + row, "1000000000", 1024)

    def test_malformed_report_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "unexpected columns"):
            verify_project_hard_limit("Project,Hard\n#1000000000,1024\n", "1000000000", 1024)


if __name__ == "__main__":
    unittest.main()
