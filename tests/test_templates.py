import json
from pathlib import Path
import unittest
from urllib.parse import urlsplit


ROOT = Path(__file__).resolve().parents[1] / "templates" / "opencode"


class TemplateTests(unittest.TestCase):
    def setUp(self):
        self.config = json.loads((ROOT / "opencode.json").read_text())
        self.slim = json.loads((ROOT / "oh-my-opencode-slim.json").read_text())

    def test_pinned_plugin_and_profile_instructions(self):
        self.assertEqual(self.config["plugins"], ["oh-my-opencode-slim@3.0.6"])
        self.assertIn("@3.0.6/", self.slim["$schema"])
        self.assertEqual(self.config["instructions"], ["{env:SOWER_FACTORY_GUARDRAILS}"])
        self.assertTrue((ROOT / "guardrails.txt").is_file())
        guardrails = (ROOT / "guardrails.txt").read_text()
        self.assertIn("background:false", guardrails)
        self.assertIn("entire final assistant text", guardrails)
        self.assertIn("no markdown or surrounding prose", guardrails)
        self.assertIn("question/reply reconciliation", guardrails)
        self.assertIn("Read all relevant comments/replies across pages", guardrails)
        self.assertIn("last processed reply", guardrails)
        self.assertIn("unchanged waiting poll publishes neither question nor summary", guardrails)
        self.assertIn("Never self-approve", guardrails)
        self.assertIn("All factory fixes must be generic and Jira-task agnostic", guardrails)
        self.assertIn("never waive required checks", guardrails)

    def test_no_mcp_starts_or_agent_grants(self):
        servers = self.config["mcp"]["servers"]
        self.assertEqual(set(servers), {"atlassian", "github", "supabase", "betterstack", "companion"})
        for server in servers.values():
            self.assertIs(server["disabled"], True)
            self.assertNotIn("headers", server)
            if "url" in server:
                url = urlsplit(server["url"])
                self.assertEqual(url.scheme, "https")
                self.assertFalse(url.query or url.username or url.password)
        for agent in self.slim["presets"][self.slim["preset"]].values():
            self.assertEqual(agent["mcps"], [])
        self.assertEqual(set(self.slim["disabled_mcps"]), {"context7", "gh_grep"})
        self.assertIs(self.slim["autoUpdate"], False)
        self.assertNotIn("disabled_hooks", self.slim)

    def test_manual_permissions_and_denies(self):
        rules = self.config["permissions"]
        self.assertEqual(rules[0], {"action": "*", "resource": "*", "effect": "ask"})
        for action in ("shell", "edit", "external_directory"):
            matching = [r for r in rules if r["action"] in ("*", action) and r["resource"] == "*"]
            self.assertEqual(matching[-1]["effect"], "ask")
        for server in ("github", "supabase", "betterstack"):
            self.assertIn({"action": server + "_*", "resource": "*", "effect": "deny"}, rules)
        for command in ("shell:sudo *", "shell:git push *"):
            self.assertIn({"action": "tool.use", "resource": command, "effect": "deny"}, self.config["policies"])

    def test_bundle_has_no_machine_specific_paths_or_auth_material(self):
        for path in ROOT.glob("*.json"):
            text = path.read_text()
            self.assertNotIn("/home/gabs", text)
            self.assertNotIn("Bearer ", text)
            self.assertNotIn('"apiKey"', text)
            self.assertNotIn('"Authorization"', text)


if __name__ == "__main__":
    unittest.main()
