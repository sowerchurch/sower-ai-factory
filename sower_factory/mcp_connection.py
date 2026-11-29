"""Interactive OAuth setup and a bounded, read-only Atlassian MCP check."""
from __future__ import annotations

import argparse
import asyncio
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
import stat
import sys
import tempfile
from pathlib import Path
from urllib.parse import parse_qs, urlparse
import webbrowser

SERVER_URL = "https://mcp.atlassian.com/v2/mcp?tools=all"
# The SDK uses this URL as OAuth's RFC 8707 resource/audience. Keep the
# endpoint-selection query off that identifier while retaining it for MCP.
OAUTH_RESOURCE_URL = "https://mcp.atlassian.com/v2/mcp"
MAX_PAGES = 20
MAX_TOOLS = 500
CHECK_TIMEOUT_SECONDS = 120
REDIRECT_URI = "http://localhost:8765/callback"
REQUESTED_SCOPES = (
    "read:me read:account offline_access "
    "read:jira:agent-interface search:jira:agent-interface write:jira:agent-interface "
    "read:confluence:agent-interface"
)


class MCPError(RuntimeError):
    """An operator-safe error containing no remote response or credential data."""


class SafeStore:
    """Private JSON implementation of MCP SDK TokenStorage."""
    def __init__(self, root: Path):
        if not root.is_absolute() or root == Path("/") or ".." in root.parts:
            raise MCPError("state directory must be an absolute, dedicated path")
        self.root = root
        self._secure_root()

    def _secure_root(self):
        cur = Path(self.root.anchor)
        for part in self.root.parts[1:]:
            cur /= part
            if cur.is_symlink():
                raise MCPError("state directory may not contain symlinks")
        self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        if not self.root.is_dir():
            raise MCPError("state path is not a directory")
        if self.root.stat().st_uid != os.getuid() or any(p.name not in {"tokens.json", "client_info.json"} for p in self.root.iterdir()):
            raise MCPError("state directory must be dedicated to this client's credentials and owned by this user")
        os.chmod(self.root, 0o700)

    def _check(self):
        cur = Path(self.root.anchor)
        for part in self.root.parts[1:]:
            cur /= part
            if cur.is_symlink():
                raise MCPError("state directory may not contain symlinks")
        if not self.root.is_dir() or self.root.is_symlink():
            raise MCPError("invalid state directory")
        os.chmod(self.root, 0o700)

    def _path(self, key):
        self._check()
        return self.root / f"{key}.json"

    def _read(self, key):
        path = self._path(key)
        try:
            fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        except FileNotFoundError:
            return None
        except OSError:
            raise MCPError("invalid credential file") from None
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) & 0o077 or info.st_size > 1_000_000:
                raise MCPError("credential file must be regular, private, and bounded")
            with os.fdopen(fd, "r") as stream:
                fd = -1
                return json.load(stream)
        finally:
            if fd >= 0: os.close(fd)

    def _write(self, key, value):
        path = self._path(key)
        if path.is_symlink():
            raise MCPError("credential file may not be a symlink")
        data = value.model_dump(mode="json", exclude_none=True)
        fd, temp = tempfile.mkstemp(prefix=".state-", dir=self.root)
        try:
            os.fchmod(fd, 0o600)
            with os.fdopen(fd, "w") as stream:
                json.dump(data, stream)
                stream.flush()
                os.fsync(stream.fileno())
            self._check()
            if path.is_symlink():
                raise MCPError("credential file may not be a symlink")
            os.replace(temp, path)
            dfd = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY)
            try: os.fsync(dfd)
            finally: os.close(dfd)
        finally:
            if os.path.exists(temp): os.unlink(temp)

    async def get_tokens(self):
        value = self._read("tokens")
        if value is None: return None
        from mcp.shared.auth import OAuthToken
        return OAuthToken.model_validate(value)

    async def set_tokens(self, value): self._write("tokens", value)

    async def get_client_info(self):
        value = self._read("client_info")
        if value is None: return None
        from mcp.shared.auth import OAuthClientInformationFull
        return OAuthClientInformationFull.model_validate(value)

    async def set_client_info(self, value): self._write("client_info", value)


def _sdk():
    try:
        from mcp.client.auth import OAuthClientProvider
        from mcp.shared.auth import OAuthClientMetadata, AuthorizationCodeResult
        from mcp.client.streamable_http import streamable_http_client
        from mcp import Client
        import httpx2
        return OAuthClientProvider, OAuthClientMetadata, AuthorizationCodeResult, streamable_http_client, Client, httpx2
    except ImportError:
        raise MCPError("MCP SDK unavailable; install requirements-mcp.txt") from None


def _cursor(result):
    return getattr(result, "next_cursor", None)


def _limited_auth(provider, httpx):
    """Keep Atlassian's advertised catalog from becoming an all-product grant."""
    class LimitedAuth(httpx.Auth):
        async def async_auth_flow(self, request):
            flow = provider.async_auth_flow(request)
            try:
                outgoing = await anext(flow)
                while True:
                    response = yield outgoing
                    if response.status_code == 401 and "scope=" not in response.headers.get("WWW-Authenticate", ""):
                        response.headers["WWW-Authenticate"] += f', scope="{REQUESTED_SCOPES}"'
                    outgoing = await flow.asend(response)
            except StopAsyncIteration:
                return
            finally:
                await flow.aclose()
    return LimitedAuth()


async def run(command, state_dir):
    store = SafeStore(state_dir)
    if command == "check" and (await store.get_tokens() is None or await store.get_client_info() is None):
        raise MCPError("No saved OAuth credentials; run auth explicitly")
    OAuthProvider, Metadata, AuthResult, streamable, Client, httpx = _sdk()

    async def redirect(url):
        if command != "auth": raise MCPError("Interactive authorization disabled")
        print("Open this authorization URL in your browser:\n" + url, flush=True)
        webbrowser.open(url)

    async def callback():
        if command != "auth": raise MCPError("Interactive authorization disabled")
        class Handler(BaseHTTPRequestHandler):
            result = None
            def do_GET(self):
                Handler.result = self.path
                self.send_response(200)
                self.send_header("Content-Type", "text/plain; charset=utf-8")
                self.end_headers()
                self.wfile.write(b"Authorization received. You can close this tab.")
            def log_message(self, *_):
                pass
        def receive():
            server = HTTPServer(("127.0.0.1", 8765), Handler)
            server.timeout = 300
            server.handle_request()
            server.server_close()
            if Handler.result is None:
                raise MCPError("authorization callback timed out")
            return REDIRECT_URI + Handler.result.removeprefix("/callback")
        pasted = await asyncio.to_thread(receive)
        parsed = urlparse(pasted)
        expected = urlparse(REDIRECT_URI)
        if (parsed.scheme, parsed.hostname, parsed.port, parsed.path) != (expected.scheme, expected.hostname, expected.port, expected.path):
            raise MCPError("redirect URL does not match the registered localhost callback")
        values = parse_qs(parsed.query)
        if values.get("error") or not values.get("code") or not values.get("state"):
            raise MCPError("redirect URL did not contain a successful authorization response")
        return AuthResult(code=values["code"][0], state=values["state"][0], iss=values.get("iss", [None])[0])

    metadata = Metadata(redirect_uris=[REDIRECT_URI], client_name="Sower Factory MCP smoke test",
                        token_endpoint_auth_method="none",
                        scope=REQUESTED_SCOPES)
    provider = OAuthProvider(OAUTH_RESOURCE_URL, metadata, store, redirect_handler=redirect, callback_handler=callback)
    try:
        async with asyncio.timeout(CHECK_TIMEOUT_SECONDS if command == "check" else 600), httpx.AsyncClient(
                auth=_limited_auth(provider, httpx), timeout=20.0) as http_client:
            transport = streamable(SERVER_URL, http_client=http_client)
            async with Client(transport, read_timeout_seconds=30) as client:
                tools, cursor, seen = [], None, set()
                for _ in range(MAX_PAGES):
                    result = await client.list_tools(cursor=cursor)
                    tools.extend(result.tools)
                    if len(tools) > MAX_TOOLS: raise MCPError("tool-list cap exceeded")
                    cursor = _cursor(result)
                    if not cursor: break
                    if cursor in seen: raise MCPError("tool-list pagination cursor repeated")
                    seen.add(cursor)
                else:
                    raise MCPError("tool-list page cap exceeded")
                names = [tool.name for tool in tools]
                if "atlassianUserInfo" not in names:
                    raise MCPError("required read-only atlassianUserInfo tool unavailable")
                result = await client.call_tool("atlassianUserInfo", {})
                if result.is_error:
                    raise MCPError("read-only MCP identity check failed")
                if command == "auth" and (await store.get_tokens() is None or await store.get_client_info() is None):
                    raise MCPError("OAuth credentials were not saved; authorization did not complete. Rerun auth interactively")
                print(json.dumps({"status": "ok", "tools": names, "expected_account_verified": False, "dispatch_ready": False}))
    except MCPError:
        raise
    except Exception:
        raise MCPError("MCP operation failed; check saved authorization or run auth interactively") from None


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("--state-dir", required=True, type=Path)
    parser.add_argument("command", choices=("auth", "check"))
    args = parser.parse_args(argv)
    try: asyncio.run(run(args.command, args.state_dir))
    except Exception as exc:
        message = str(exc) if isinstance(exc, MCPError) else "MCP operation failed; verify credentials and SDK installation"
        print(f"MCP connection failed: {message}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
