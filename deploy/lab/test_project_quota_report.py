import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from project_quota_report import (
    verify_project_hard_limit,
    verify_concurrent_quota_rejection,
    verify_xfs_enospc_is_project_quota_exhaustion,
)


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

    def test_xfs_enospc_is_attributed_to_project_quota(self):
        report = HEADER + f"{PROJECT},ok,ok,700,0,1024,,1,0,0,\n"
        self.assertEqual(
            324 * 1024,
            verify_xfs_enospc_is_project_quota_exhaustion(
                report, "1000000000", 1024, 24 * (1 << 30), 700 * 1024
            ),
        )

    def test_xfs_enospc_with_physical_space_exhausted_is_rejected(self):
        report = HEADER + f"{PROJECT},ok,ok,700,0,1024,,1,0,0,\n"
        with self.assertRaisesRegex(ValueError, "physical space exhaustion is possible"):
            verify_xfs_enospc_is_project_quota_exhaustion(
                report, "1000000000", 1024, 100, 700 * 1024
            )

    def test_xfs_enospc_with_available_project_quota_is_rejected(self):
        report = HEADER + f"{PROJECT},ok,ok,100,0,1024,,1,0,0,\n"
        with self.assertRaisesRegex(ValueError, "project quota exhaustion is not proven"):
            verify_xfs_enospc_is_project_quota_exhaustion(
                report, "1000000000", 1024, 24 * (1 << 30), 700 * 1024
            )

    def test_concurrent_rejection_requires_quota_usage_and_allocations(self):
        report = HEADER + f"{PROJECT},ok,ok,900,0,1024,,2,0,0,\n"
        self.assertEqual(
            124 * 1024,
            verify_concurrent_quota_rejection(
                report,
                "1000000000",
                1024,
                4 * 700 * 1024,
                2 * 700 * 1024,
                700 * 1024,
                900 * 1024,
            ),
        )

    def test_concurrent_rejection_requires_space_for_both_writes(self):
        report = HEADER + f"{PROJECT},ok,ok,900,0,1024,,2,0,0,\n"
        with self.assertRaisesRegex(
            ValueError, "at least 2867200 bytes are required"
        ):
            verify_concurrent_quota_rejection(
                report,
                "1000000000",
                1024,
                1200 * 1024,
                1200 * 1024,
                700 * 1024,
                900 * 1024,
            )

    def test_concurrent_rejection_requires_post_write_global_headroom(self):
        report = HEADER + f"{PROJECT},ok,ok,900,0,1024,,2,0,0,\n"
        with self.assertRaisesRegex(ValueError, "must remain to rule out concurrent physical space exhaustion"):
            verify_concurrent_quota_rejection(
                report,
                "1000000000",
                1024,
                4 * 700 * 1024,
                1200 * 1024,
                700 * 1024,
                900 * 1024,
            )

    def test_concurrent_rejection_rejects_both_writers_below_limit(self):
        report = HEADER + f"{PROJECT},ok,ok,100,0,1024,,2,0,0,\n"
        with self.assertRaisesRegex(ValueError, "quota exhaustion is not proven"):
            verify_concurrent_quota_rejection(
                report,
                "1000000000",
                1024,
                4 * 700 * 1024,
                2 * 700 * 1024,
                700 * 1024,
                200 * 1024,
            )

    def test_concurrent_allocations_cannot_exceed_hard_limit(self):
        report = HEADER + f"{PROJECT},ok,ok,1024,0,1024,,2,0,0,\n"
        with self.assertRaisesRegex(ValueError, "above the 1048576-byte"):
            verify_concurrent_quota_rejection(
                report,
                "1000000000",
                1024,
                4 * 700 * 1024,
                2 * 700 * 1024,
                700 * 1024,
                1100 * 1024,
            )


if __name__ == "__main__":
    unittest.main()
