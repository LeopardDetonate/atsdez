"""Exercise operator sequencing without Docker, an HTTP listener or operator state."""

import contextlib
import io
import sys
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "deploy/testnet-recovery-1/observatory"))
import rollout

sys.path.pop(0)


class RolloutTest(unittest.TestCase):
    def operation(self, action, failed=False, low_space=False):
        state = [2 if action == "undo-peers" else 1 if action in ("undo-discoveries", "peers") else 0]
        changes = []

        def config(stage):
            return {
                "node": {"image": str(stage == 2)},
                "explorer": {"image": str(stage > 0)},
                "postgres": {"image": "pg"},
            }

        def inspect(role):
            image = config(state[0])[role]["image"]
            return {"Id": role + image, "Image": image}

        def verify(role, container, expected):
            self.assertEqual(container["Image"], expected["image"])

        def compose(stage, *args):
            self.assertEqual(
                args[:7], ("up", "-d", "--no-deps", "--no-build", "--pull", "never", "--force-recreate")
            )
            changes.append((stage, args[7:]))
            state[0] = stage

        def docker(cmd, *args, **kwargs):
            self.assertIn(cmd, ("ps", "exec", "info"))
            if cmd == "exec":
                self.assertEqual(args[1], "postgrespg")
                self.assertEqual(kwargs["input"].startswith(b"\\set verify_only"), action != "index")
            return "lab"

        check = Mock(return_value={})
        if failed:
            check.side_effect = ValueError("held")
        usage = Mock(free=(1 if low_space else 40) * 1024**3, used=20, total=80)
        with (
            patch.multiple(
                rollout,
                validate=Mock(),
                config=config,
                inspect=inspect,
                verify_container=verify,
                compose=compose,
                docker=docker,
                check=check,
            ),
            patch.object(rollout.shutil, "disk_usage", return_value=usage),
            patch.object(sys, "argv", ["rollout.py", action]),
            contextlib.redirect_stdout(io.StringIO()),
        ):
            if failed or low_space:
                with self.assertRaises(ValueError):
                    rollout.main()
            else:
                rollout.main()
        if action.startswith("undo-"):
            check.assert_not_called()
        return changes

    def test_only_required_services_are_replaced(self):
        for action in ("preflight", "index"):
            self.assertEqual(self.operation(action), [])
        self.assertEqual(self.operation("discoveries"), [(1, ("explorer",))])
        self.assertEqual(self.operation("peers"), [(2, ("explorer", "node"))])
        self.assertEqual(self.operation("undo-peers"), [(1, ("explorer", "node"))])
        self.assertEqual(self.operation("undo-discoveries"), [(0, ("explorer",))])

    def test_stop_before_mutation(self):
        for action in ("discoveries", "peers"):
            self.assertEqual(self.operation(action, failed=True), [])
            self.assertEqual(self.operation(action, low_space=True), [])


if __name__ == "__main__":
    unittest.main()
