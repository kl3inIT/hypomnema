import json
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("race_parts.sh")


def race_parts(matrix):
    with tempfile.NamedTemporaryFile("w", suffix=".yml") as workflow:
        workflow.write(json.dumps(matrix, separators=(",", ":")))
        workflow.flush()
        return subprocess.run(
            ["bash", str(SCRIPT), workflow.name, "control-plane-1of2", "a", "b", "c"],
            capture_output=True, text=True,
        )


class RacePartsTest(unittest.TestCase):
    def test_a_part_takes_every_other_package(self):
        result = race_parts(["clients", "control-plane-1of2", "control-plane-2of2"])
        self.assertEqual((result.returncode, result.stdout), (0, "a\nc\n"))

    def test_a_list_that_does_not_run_each_package_once_fails(self):
        cases = [
            ("a part missing", ["control-plane-1of2"]),
            ("the whole group beside its parts", ["control-plane", "control-plane-1of2", "control-plane-2of2"]),
        ]
        for name, matrix in cases:
            with self.subTest(name=name):
                self.assertEqual(race_parts(matrix).returncode, 1)


if __name__ == "__main__":
    unittest.main()
