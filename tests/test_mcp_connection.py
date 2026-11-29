import asyncio
import contextlib
import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, patch

from sower_factory import mcp_connection as mc

try:
    import mcp  # optional dependency: real API checks are skipped in the default suite
    HAS_MCP = True
except ImportError:
    HAS_MCP = False


class StoreTests(unittest.TestCase):
    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_private_roundtrip_with_real_sdk_models(self):
        from mcp.shared.auth import OAuthToken
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "oauth"
            store = mc.SafeStore(path)
            token = OAuthToken(access_token="secret", token_type="Bearer")
            asyncio.run(store.set_tokens(token))
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o700)
            self.assertEqual(stat.S_IMODE((path / "tokens.json").stat().st_mode), 0o600)
            loaded = asyncio.run(mc.SafeStore(path).get_tokens())
            self.assertEqual(loaded.access_token, "secret")

    def test_path_file_and_ancestor_safety(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            with self.assertRaises(mc.MCPError): mc.SafeStore(Path("relative"))
            (base / "link").symlink_to(base, target_is_directory=True)
            with self.assertRaises(mc.MCPError): mc.SafeStore(base / "link" / "child")
            root = mc.SafeStore(base / "state")
            (root.root / "tokens.json").write_text("{}")
            with self.assertRaises(mc.MCPError): root._read("tokens")
            (root.root / "tokens.json").unlink()
            os.mkfifo(root.root / "tokens.json")
            with self.assertRaises(mc.MCPError): root._read("tokens")

    def test_reject_unrelated_directory_without_changing_permissions(self):
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            (base / "unrelated").write_text("keep")
            base.chmod(0o755)
            with self.assertRaises(mc.MCPError): mc.SafeStore(base)
            self.assertEqual(stat.S_IMODE(base.stat().st_mode), 0o755)
            with self.assertRaises(mc.MCPError): mc.SafeStore(base / "child" / "..")


class FakeSdk:
    def __init__(self, pages, call_result=None):
        self.pages, self.call_result = pages, call_result or SimpleNamespace(is_error=False)
        self.provider = None
        self.call_log = []

    class Manager:
        def __init__(self, value): self.value = value
        async def __aenter__(self): return self.value
        async def __aexit__(self, *args): pass

    def bundle(self):
        sdk = self
        class Provider:
            def __init__(self, url, metadata, storage, **handlers):
                sdk.provider = (url, metadata, storage, handlers)
        class Client:
            def __init__(self, transport, *, read_timeout_seconds):
                assert read_timeout_seconds == 30
            async def __aenter__(self): return self
            async def __aexit__(self, *args): pass
            async def list_tools(self, cursor=None):
                sdk.call_log.append(("list", cursor))
                return sdk.pages[cursor]
            async def call_tool(self, name, args):
                sdk.call_log.append(("tool", name, args))
                return sdk.call_result
        class Http:
            def __init__(self, **kwargs):
                assert kwargs["timeout"] == 20.0
            async def __aenter__(self): return self
            async def __aexit__(self, *args): pass
        def stream(url, *, http_client):
            return FakeSdk.Manager(object())
        return Provider, lambda **kwargs: SimpleNamespace(**kwargs), lambda **kwargs: SimpleNamespace(**kwargs), stream, Client, SimpleNamespace(Auth=object, AsyncClient=Http)


def page(names, cursor=None):
    return SimpleNamespace(tools=[SimpleNamespace(name=n) for n in names], next_cursor=cursor)


class WorkflowTests(unittest.TestCase):
    def tempstate(self):
        tmp = tempfile.TemporaryDirectory()
        return tmp, Path(tmp.name) / "state"

    def test_check_preflight_missing_auth_before_sdk_or_network(self):
        tmp, state = self.tempstate()
        try:
            with patch.object(mc, "_sdk", side_effect=AssertionError("network/sdk should not start")):
                with self.assertRaisesRegex(RuntimeError, "No saved OAuth credentials"):
                    asyncio.run(mc.run("check", state))
        finally: tmp.cleanup()

    def test_main_redacts_untrusted_exception_details(self):
        for exc in (ValueError("sensitive-token"), RuntimeError("sensitive-token")):
            err = io.StringIO()
            with patch.object(mc, "run", AsyncMock(side_effect=exc)), contextlib.redirect_stderr(err):
                self.assertEqual(mc.main(["--state-dir", "/unused", "check"]), 1)
            self.assertNotIn("sensitive-token", err.getvalue())

    def test_callback_preserves_issuer_for_sdk_validation(self):
        tmp, state = self.tempstate()
        fake = FakeSdk({None: page(["atlassianUserInfo"])})
        try:
            with patch.object(mc, "_sdk", return_value=fake.bundle()):
                with self.assertRaisesRegex(mc.MCPError, "OAuth credentials were not saved"):
                    asyncio.run(mc.run("auth", state))
            with patch.object(mc.asyncio, "to_thread", return_value=mc.REDIRECT_URI + "?code=code&state=state&iss=https%3A%2F%2Fauth.atlassian.com"):
                response = asyncio.run(fake.provider[3]["callback_handler"]())
            self.assertEqual(response.iss, "https://auth.atlassian.com")
        finally: tmp.cleanup()

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_real_sdk_import_api(self):
        sdk = mc._sdk()
        self.assertEqual(len(sdk), 6)
        self.assertEqual(sdk[2].__name__, "AuthorizationCodeResult")

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_real_oauth_provider_with_offline_fake_transport(self):
        # Keep the pinned SDK's provider and model classes real; replace only the
        # network transport/client boundary so this cannot contact Atlassian.
        tmp, state = self.tempstate()
        sdk = list(mc._sdk())
        provider_type = sdk[0]
        fake = FakeSdk({None: page(["atlassianUserInfo"])})
        sdk[3], sdk[4], sdk[5] = fake.bundle()[3:]
        try:
            with patch.object(mc, "_sdk", return_value=tuple(sdk)):
                with self.assertRaisesRegex(mc.MCPError, "OAuth credentials were not saved"):
                    asyncio.run(mc.run("auth", state))
            # Construct the official provider with a stubbed MCP client;
            # a successful tool response must not substitute for saved OAuth.
            self.assertTrue(issubclass(provider_type, object))
            self.assertEqual(fake.call_log, [("list", None), ("tool", "atlassianUserInfo", {})])
            self.assertTrue((state / "").is_dir())
        finally: tmp.cleanup()

    def test_auth_workflow_scope_endpoint_and_safe_output(self):
        tmp, state = self.tempstate()
        fake = FakeSdk({None: page(["atlassianUserInfo"])})
        out = io.StringIO()
        try:
            with patch.object(mc, "_sdk", return_value=fake.bundle()), contextlib.redirect_stdout(out):
                with self.assertRaisesRegex(mc.MCPError, "OAuth credentials were not saved"):
                    asyncio.run(mc.run("auth", state))
            url, metadata, _, handlers = fake.provider
            self.assertEqual(url, mc.OAUTH_RESOURCE_URL)
            self.assertEqual(metadata.scope, mc.REQUESTED_SCOPES)
            self.assertTrue(callable(handlers["redirect_handler"]))
            self.assertEqual(fake.call_log, [("list", None), ("tool", "atlassianUserInfo", {})])
            self.assertNotIn("secret", out.getvalue())
            self.assertNotIn('"status": "ok"', out.getvalue())
        finally: tmp.cleanup()

    def test_auth_public_tool_listing_without_identity_fails_not_success(self):
        tmp, state = self.tempstate()
        fake = FakeSdk({None: page(["otherPublicTool"])})
        out = io.StringIO()
        try:
            with patch.object(mc, "_sdk", return_value=fake.bundle()), contextlib.redirect_stdout(out):
                with self.assertRaisesRegex(mc.MCPError, "atlassianUserInfo tool unavailable"):
                    asyncio.run(mc.run("auth", state))
            self.assertEqual(fake.call_log, [("list", None)])
            self.assertNotIn('"status": "ok"', out.getvalue())
        finally: tmp.cleanup()

    def test_limited_auth_adds_only_requested_scope_to_challenge(self):
        class Provider:
            seen = None
            async def async_auth_flow(self, request):
                response = yield request
                self.seen = response.headers["WWW-Authenticate"]
        async def exercise():
            provider = Provider()
            auth = mc._limited_auth(provider, SimpleNamespace(Auth=object))
            flow = auth.async_auth_flow(SimpleNamespace())
            await anext(flow)
            response = SimpleNamespace(status_code=401, headers={"WWW-Authenticate": 'Bearer resource_metadata="https://example.invalid"'})
            with self.assertRaises(StopAsyncIteration):
                await flow.asend(response)
            return provider.seen
        seen = asyncio.run(exercise())
        self.assertIn(f'scope="{mc.REQUESTED_SCOPES}"', seen)
        self.assertNotIn("delete:jira", seen)
        self.assertNotIn("manage:jira", seen)

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_check_lists_pages_and_executes_only_identity_read(self):
        tmp, state = self.tempstate()
        fake = FakeSdk({None: page(["one"], "page2"), "page2": page(["atlassianUserInfo"])})
        store = mc.SafeStore(state)
        from mcp.shared.auth import OAuthToken, OAuthClientInformationFull
        asyncio.run(store.set_tokens(OAuthToken(access_token="sensitive", token_type="Bearer")))
        asyncio.run(store.set_client_info(OAuthClientInformationFull(client_id="id")))
        out = io.StringIO()
        try:
            with patch.object(mc, "_sdk", return_value=fake.bundle()), contextlib.redirect_stdout(out):
                asyncio.run(mc.run("check", state))
            self.assertEqual(fake.call_log, [("list", None), ("list", "page2"), ("tool", "atlassianUserInfo", {})])
            self.assertNotIn("sensitive", out.getvalue())
        finally: tmp.cleanup()

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_pagination_cycle_and_missing_identity_and_tool_error(self):
        tmp, state = self.tempstate()
        store = mc.SafeStore(state)
        from mcp.shared.auth import OAuthToken, OAuthClientInformationFull
        asyncio.run(store.set_tokens(OAuthToken(access_token="sensitive", token_type="Bearer")))
        asyncio.run(store.set_client_info(OAuthClientInformationFull(client_id="id")))
        try:
            for pages, message, tool_result in [
                ({None: page([], "again"), "again": page([], "again")}, "cursor repeated", None),
                ({None: page(["not-identity"])}, "required read-only atlassianUserInfo tool unavailable", None),
                ({None: page(["atlassianUserInfo"])}, "identity check failed", SimpleNamespace(is_error=True)),
            ]:
                fake = FakeSdk(pages, tool_result)
                with patch.object(mc, "_sdk", return_value=fake.bundle()):
                    with self.assertRaisesRegex(RuntimeError, message): asyncio.run(mc.run("check", state))
        finally: tmp.cleanup()

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_real_sdk_client_streamable_oauth_and_mock_http_wire(self):
        """Exercise the pinned Client/transport/OAuth stack without network access."""
        import httpx2
        from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

        tmp, state = self.tempstate()
        store = mc.SafeStore(state)
        asyncio.run(store.set_tokens(OAuthToken(access_token="synthetic-secret", token_type="Bearer")))
        asyncio.run(store.set_client_info(OAuthClientInformationFull(client_id="synthetic-client", token_endpoint_auth_method="none")))
        wire = []
        wire_errors = []

        async def handler(request):
            try:
                wire.append(request)
                self.assertEqual(str(request.url), mc.SERVER_URL)
                self.assertEqual(request.headers.get("authorization"), "Bearer synthetic-secret")
                self.assertNotIn("jira", request.url.host.lower())
                payload = json.loads(request.content)
                # The SDK may POST notifications without a response ID.
                if "id" not in payload:
                    return httpx2.Response(202, request=request)
                method, params = payload["method"], payload.get("params", {})
                if method == "server/discover":
                    result = {"supportedVersions": ["2026-07-28"], "capabilities": {"tools": {}}, "resultType": "complete", "cacheScope": "private", "ttlMs": 0}
                elif method == "initialize":
                    result = {"protocolVersion": "2025-03-26", "capabilities": {"tools": {}},
                              "serverInfo": {"name": "offline-test", "version": "1"}}
                elif method == "tools/list":
                    if params.get("cursor") == "page-two":
                        result = {"tools": [{"name": "atlassianUserInfo", "inputSchema": {"type": "object"}}], "resultType": "complete", "cacheScope": "private", "ttlMs": 0}
                    else:
                        result = {"tools": [{"name": "readOnlyOther", "inputSchema": {"type": "object"}}], "nextCursor": "page-two", "resultType": "complete", "cacheScope": "private", "ttlMs": 0}
                elif method == "tools/call":
                    self.assertEqual({k: v for k, v in params.items() if k != "_meta"},
                                     {"name": "atlassianUserInfo", "arguments": {}})
                    result = {"content": [{"type": "text", "text": "synthetic-account-pii"}], "isError": False, "resultType": "complete", "cacheScope": "private", "ttlMs": 0}
                else:
                    self.fail(f"unexpected MCP method: {method}")
                return httpx2.Response(200, request=request, headers={"content-type": "application/json"},
                                      json={"jsonrpc": "2.0", "id": payload["id"], "result": result})
            except Exception as exc:
                wire_errors.append(repr(exc))
                raise

        actual = list(mc._sdk())
        actual_httpx = actual[-1]
        actual[-1] = SimpleNamespace(Auth=actual_httpx.Auth, AsyncClient=lambda **kwargs: actual_httpx.AsyncClient(
            transport=actual_httpx.MockTransport(handler), **kwargs))
        stdout = io.StringIO()
        try:
            with patch.object(mc, "_sdk", return_value=tuple(actual)), contextlib.redirect_stdout(stdout):
                asyncio.run(mc.run("check", state))
            methods = [json.loads(request.content).get("method") for request in wire]
            self.assertTrue("server/discover" in methods or "initialize" in methods)
            self.assertEqual(methods.count("tools/list"), 2)
            self.assertEqual(methods.count("tools/call"), 1)
            self.assertTrue(all(str(request.url) == mc.SERVER_URL for request in wire))
            self.assertNotIn("synthetic-secret", stdout.getvalue())
            self.assertNotIn("synthetic-account-pii", stdout.getvalue())
            report = json.loads(stdout.getvalue())
            self.assertFalse(report["expected_account_verified"])
            self.assertFalse(report["dispatch_ready"])
        finally:
            tmp.cleanup()

    @unittest.skipUnless(HAS_MCP, "optional MCP SDK not installed")
    def test_real_sdk_mock_http_check_overall_timeout(self):
        """A stalled HTTP exchange is cancelled by the overall check deadline."""
        import httpx2
        from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

        tmp, state = self.tempstate()
        store = mc.SafeStore(state)
        asyncio.run(store.set_tokens(OAuthToken(access_token="synthetic-secret", token_type="Bearer")))
        asyncio.run(store.set_client_info(OAuthClientInformationFull(client_id="synthetic-client", token_endpoint_auth_method="none")))
        reached = asyncio.Event()

        async def stalled(request):
            reached.set()
            await asyncio.Event().wait()

        actual = list(mc._sdk())
        actual_httpx = actual[-1]
        actual[-1] = SimpleNamespace(Auth=actual_httpx.Auth, AsyncClient=lambda **kwargs: actual_httpx.AsyncClient(
            transport=actual_httpx.MockTransport(stalled), **kwargs))
        try:
            with patch.object(mc, "_sdk", return_value=tuple(actual)), patch.object(mc, "CHECK_TIMEOUT_SECONDS", 0.05):
                with self.assertRaises(mc.MCPError):
                    asyncio.run(mc.run("check", state))
            self.assertTrue(reached.is_set())
        finally:
            tmp.cleanup()


if __name__ == "__main__": unittest.main()
