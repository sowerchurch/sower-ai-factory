import json, os, tempfile, unittest
from pathlib import Path
from sower_factory.config import load, validate
from sower_factory.state import Store
from sower_factory.jira import Jira

class Response:
    status=200
    def __init__(self, value, url="https://sowerchurch.atlassian.net/api"):
        self.value=value; self.url=url
    def read(self): return json.dumps(self.value).encode()
    def geturl(self): return self.url

class QueueTransport:
    def __init__(self, values): self.values=list(values); self.requests=[]
    def __call__(self, req):
        self.requests.append(req)
        item=self.values.pop(0)
        if isinstance(item, Exception): raise item
        return item

class FoundationTests(unittest.TestCase):
    def test_disabled_defaults_and_validation(self):
        with tempfile.TemporaryDirectory() as d:
            p=Path(d)/"factory"/"runtime.json"; p.parent.mkdir()
            p.write_text("{}")
            c=load(p)
            self.assertFalse(c["enabled"]); self.assertEqual(c["jira_project"],"SOW")
            validate(c)
            self.assertEqual(c["profile_dir"],str(p.parent.parent.resolve()))
            self.assertEqual(c["state_dir"],str((p.parent.parent/"state").resolve()))
            with self.assertRaises(ValueError): validate(c,active=True)
            c["allowed_paths"]=["."]
            with self.assertRaises(ValueError): validate(c)
    def test_claim_consume_lock_persist(self):
        with tempfile.TemporaryDirectory() as d:
            s=Store(Path(d)/"state.sqlite")
            row=s.claim("SOW-1","approval",{"phase":"new"})
            self.assertIsNotNone(row); self.assertIsNone(s.claim("SOW-1","other",{}))
            self.assertTrue(s.consume(row["run_id"],"comment")); self.assertFalse(s.consume(row["run_id"],"comment"))
            with s.lock():
                with self.assertRaises(RuntimeError):
                    with s.lock(): pass
            s.save({**row,"phase":"done"}); s.close()
            s=Store(Path(d)/"state.sqlite"); self.assertEqual(s.get("SOW-1")["phase"],"done"); s.close()

    def client(self, transport):
        os.environ["JIRA_EMAIL"]="person@example.com"; os.environ["JIRA_API_TOKEN"]="test-secret"
        return Jira({"jira_base_url":"https://sowerchurch.atlassian.net", "jira_project":"SOW",
                     "statuses":{"ready":"Ready"}}, transport)

    def test_search_paginates_and_rejects_missing_metadata(self):
        transport=QueueTransport([Response({"issues":[{"key":"SOW-1"}],"isLast":False,"nextPageToken":"next"}),
                                  Response({"issues":[{"key":"SOW-2"}],"isLast":True})])
        client=self.client(transport)
        self.assertEqual([x["key"] for x in client.search_ready()], ["SOW-1","SOW-2"])
        self.assertEqual(json.loads(transport.requests[1].data)["nextPageToken"],"next")
        with self.assertRaisesRegex(RuntimeError,"pagination"):
            self.client(QueueTransport([Response({"issues":[],"isLast":False,"nextPageToken":"repeat"}),
                                        Response({"issues":[],"isLast":False,"nextPageToken":"repeat"})])).search_ready()
        with self.assertRaisesRegex(RuntimeError,"metadata"):
            self.client(QueueTransport([Response({"issues":[]})])).search_ready()

    def test_comment_pagination_and_label_operations(self):
        transport=QueueTransport([Response({"comments":[{"id":"1"}],"startAt":0,"total":2}),
                                  Response({"comments":[{"id":"2"}],"startAt":1,"total":2}),
                                  Response({})])
        client=self.client(transport)
        self.assertEqual(len(client.comments("SOW-1")),2)
        client.update_labels("SOW-1",add=["new"],remove=["old"])
        self.assertEqual(json.loads(transport.requests[2].data), {"update":{"labels":[{"add":"new"},{"remove":"old"}]}})

    def test_redirect_refusal_and_sanitized_error(self):
        client=self.client(None)
        from urllib.error import HTTPError
        from urllib.request import Request
        from sower_factory.jira import _NoRedirect
        req=Request("https://sowerchurch.atlassian.net/x",headers={"Authorization":client.auth})
        with self.assertRaises(HTTPError):
            _NoRedirect().redirect_request(req,None,302,"Found",{},"https://evil.example/")
        transport=QueueTransport([HTTPError("https://sowerchurch.atlassian.net",500,"bad",{},None)])
        with self.assertRaises(RuntimeError) as caught: self.client(transport)._request("GET","/x")
        self.assertNotIn("test-secret",str(caught.exception))

if __name__=="__main__": unittest.main()
