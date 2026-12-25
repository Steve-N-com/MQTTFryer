import unittest
from version import calculate, stable_aliases, version_tuple


def pr(number, branch, at):
    return dict(number=number, base=branch, merged_at=at)


class VersionTests(unittest.TestCase):
    def test_initial_and_build_increment(self):
        self.assertEqual(calculate([], "2026-01-01", 1), "v0.0.1")
        self.assertEqual(calculate([], "2026-01-01", 2), "v0.0.2")

    def test_merges_and_reset(self):
        pulls = [pr(5, "main", "2026-01-05"), pr(1, "main", "2026-01-01"),
                 pr(2, "main", "2026-01-02"), pr(3, "release", "2026-01-03"),
                 pr(4, "feature", "2026-01-04"), pr(6, "main", None)]
        self.assertEqual(calculate(pulls, "2026-01-02", 3), "v0.2.3")
        self.assertEqual(calculate(pulls, "2026-01-03", 4), "v1.0.4")
        self.assertEqual(calculate(pulls, "2026-01-06", 5), "v1.1.5")
        self.assertEqual(calculate(pulls + [pulls[0]], "2026-01-06", 5), "v1.1.5")
        self.assertEqual(calculate(pulls + [pr(7, "release", "2026-01-07")], "2026-01-07", 6), "v2.0.6")

    def test_stable_aliases(self):
        self.assertEqual(stable_aliases("v0.1.8", {}), ["v0.1", "v0", "latest"])
        current = {"v1": "v1.2.10", "v1.2": "v1.2.10"}
        self.assertEqual(stable_aliases("v1.2.9", current), [])
        self.assertEqual(stable_aliases("v1.1.11", current), ["v1.1"])
        self.assertEqual(stable_aliases("v1.2.10", current), ["v1.2", "v1", "latest"])
        self.assertEqual(stable_aliases("v2.0.11", current), ["v2.0", "v2", "latest"])
        self.assertEqual(stable_aliases("v0.3.12", current), ["v0.3", "v0"])
        self.assertEqual(stable_aliases("v1.10.12", current), ["v1.10", "v1", "latest"])

    def test_invalid_version(self):
        with self.assertRaises(ValueError):
            version_tuple("v01.0.1")
        with self.assertRaises(ValueError):
            calculate([], "2026-01-01", 0)


if __name__ == "__main__":
    unittest.main()
