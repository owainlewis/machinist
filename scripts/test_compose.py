import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


class ComposeTests(unittest.TestCase):
    def setUp(self):
        text = (ROOT / "compose.yaml").read_text(encoding="utf-8")
        self.services = dict(re.findall(r"(?ms)^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:\n|^\S|\Z)", text.split("\nservices:\n")[1]))

    def test_control_plane_is_published_on_loopback_only(self):
        self.assertEqual(re.findall(r"ports: (.*)", self.services["control-plane"]), ['["127.0.0.1:7331:7331"]'])
        self.assertNotIn("ports:", self.services["runner"])

    def test_runner_cannot_reach_the_control_plane_database_or_config(self):
        runner = self.services["runner"]
        self.assertNotIn("control-plane-state", runner)
        self.assertEqual(re.findall(r"source: (.*)", runner), ["${MACHINIST_DIR:-../my-machinist}/runner.yaml"])
        self.assertIn("read_only: true", runner)

    def test_env_file_stays_out_of_git_and_the_image_build(self):
        for name in (".gitignore", "deploy/kubernetes/runner.Dockerfile.dockerignore"):
            self.assertIn(".env", (ROOT / name).read_text(encoding="utf-8").splitlines(), name)

    def test_setup_matches_the_defaults_it_rewrites(self):
        self.assertIn("\n  listen: 127.0.0.1:", (ROOT / "examples/config.yaml").read_text(encoding="utf-8"))
        self.assertIn("\ncontrol_plane: http://127.0.0.1:", (ROOT / "examples/runner.yaml").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
