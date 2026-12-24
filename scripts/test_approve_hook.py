import importlib.machinery
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

loader = importlib.machinery.SourceFileLoader(
    "approve_hook", str(Path(__file__).with_name("ajq-approve-hook"))
)
hook = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
loader.exec_module(hook)

JOB = "01a2a90c-e7ef-797c-a904-c1fe007faee0"
FIRST = 9007199254740993


class HookTest(unittest.TestCase):
    def test_page_restart_and_duplicate(self):
        def event(event_id, kind, state, basis=None):
            return {
                "id": event_id, "job_id": JOB, "type": kind, "to_state": state,
                "at": "2026-12-24T01:02:03Z",
                "detail": {"basis": basis, "reason": "EXTERNAL TEXT"},
            }

        events = [
            event(FIRST, "created", "awaiting_approval"),
            event(FIRST + 1, "approved", "queued", "auto:readonly-v1"),
            event(FIRST + 2, "cancelled", "cancelled"),
            event(FIRST + 3, "created", "queued"),
        ]
        cursors = []

        def request(command):
            if command.startswith("ajq job get "):
                return {"id": JOB, "created_by": "mcp-test", "workdir": "/work/test",
                        "prompt": "EXTERNAL TEXT", "title": "EXTERNAL TEXT",
                        "agent": "codex", "permission": "read_only", "tier": "standard"}
            after = int(command.split()[5])
            cursors.append(after)
            page = [row for row in events if row["id"] > after][:2]
            return {"events": page[:1] + page}

        config = {"ui_url": "https://ajq.example/ui/", "requesters": {"mcp-test": "Test"},
                  "workdirs": {"/work/test": "Test project"}, "rules": ["auto:readonly-v1"]}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with patch.object(hook, "PAGE_SIZE", 2):
                with patch.object(hook, "publish", side_effect=OSError("delivery failed")):
                    with self.assertRaises(OSError):
                        hook.poll(root, config, request)
                self.assertFalse((root / "cursor").exists())

                save_position = hook.save_position

                def stop_after_publish(path, event_id):
                    if event_id == FIRST + 1:
                        raise KeyboardInterrupt
                    save_position(path, event_id)

                with patch.object(hook, "save_position", stop_after_publish):
                    with self.assertRaises(KeyboardInterrupt):
                        hook.poll(root, config, request)
                self.assertEqual((root / "cursor").read_text().strip(), str(FIRST))
                inbox = root / "notifications"
                delivered = inbox / f"{FIRST + 1}.json"
                inode = delivered.stat().st_ino
                hook.poll(root, config, request)
                hook.poll(root, config, request)

            self.assertEqual((root / "cursor").read_text().strip(), str(FIRST + 3))
            self.assertEqual(sorted(p.name for p in inbox.iterdir()),
                             [f"{i}.json" for i in range(FIRST, FIRST + 3)])
            self.assertEqual(delivered.stat().st_ino, inode)
            notice = json.loads(delivered.read_text())
            self.assertEqual(notice["basis"], "auto:readonly-v1")
            self.assertEqual(notice["requester"], "Test")
            self.assertEqual(notice["url"], f"https://ajq.example/ui/#job={JOB}")
            self.assertNotIn("EXTERNAL TEXT", delivered.read_text())
            self.assertEqual(cursors, [0, 0, FIRST, FIRST + 2, FIRST + 3, FIRST + 3])


if __name__ == "__main__":
    unittest.main()
