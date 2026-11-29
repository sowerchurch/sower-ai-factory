"""Small fail-closed Jira Cloud and Confluence REST client."""
import base64, json, os, urllib.error, urllib.parse, urllib.request

class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(req.full_url, code, "redirect refused", headers, fp)

def text(value):
    if isinstance(value,str): return value
    if not isinstance(value,dict): return ""
    content=value.get("content")
    if isinstance(content,list):
        return "".join((text(x) + ("\n" if x.get("type") in ("paragraph","heading","listItem") else "")) for x in content if isinstance(x,dict)).rstrip()
    return str(value.get("text", ""))

class Jira:
    def __init__(self, config, transport=None):
        self.config=config; self.base=config["jira_base_url"].rstrip("/"); self.transport=transport
        u=urllib.parse.urlsplit(self.base)
        if u.scheme!="https" or not u.hostname or u.username or u.password or u.path not in ("", "/") or u.query or u.fragment:
            raise ValueError("unsafe Jira origin")
        self.opener=urllib.request.build_opener(_NoRedirect())
        email=os.environ.get("JIRA_EMAIL"); token=os.environ.get("JIRA_API_TOKEN")
        if not email or not token: raise ValueError("JIRA_EMAIL and JIRA_API_TOKEN are required")
        self.auth="Basic "+base64.b64encode((email+":"+token).encode()).decode()
    def _request(self, method, path, body=None):
        url=self.base+path
        req=urllib.request.Request(url, data=json.dumps(body).encode() if body is not None else None,
             headers={"Authorization":self.auth,"Accept":"application/json","Content-Type":"application/json"},method=method)
        try:
            response=(self.transport(req) if self.transport else self.opener.open(req,timeout=20))
            if urllib.parse.urlsplit(response.geturl()).netloc != urllib.parse.urlsplit(self.base).netloc: raise ValueError("cross-origin redirect refused")
            status=getattr(response,"status",200)
            raw=response.read()
            if status < 200 or status >= 300: raise ValueError(f"Atlassian HTTP status {status}")
            return json.loads(raw) if raw else {}
        except (urllib.error.URLError, TimeoutError, json.JSONDecodeError) as e:
            raise RuntimeError("Atlassian request failed") from None
    def search_ready(self):
        project=self.config["jira_project"]
        if not isinstance(project, str) or not project.isalnum(): raise ValueError("invalid Jira project key")
        jql='project = %s AND labels = "ai-ready" AND status = %s ORDER BY updated ASC' % (project, json.dumps(self.config["statuses"]["ready"]))
        out=[]; token=None; seen=set()
        while True:
            body={"jql":jql,"maxResults":100,"fields":["summary","description","issuetype","status","labels","issuelinks","subtasks","updated"]}
            if token: body["nextPageToken"]=token
            page=self._request("POST","/rest/api/3/search/jql",body)
            issues=page.get("issues")
            if not isinstance(issues,list): raise RuntimeError("malformed Jira search page")
            out.extend(issues)
            if type(page.get("isLast")) is not bool: raise RuntimeError("malformed Jira pagination metadata")
            if page["isLast"]: return out
            next_token=page.get("nextPageToken")
            if not isinstance(next_token,str) or not next_token or next_token in seen or next_token==token:
                raise RuntimeError("incomplete Jira pagination")
            seen.add(next_token); token=next_token
    def issue(self,key):
        fields="summary,description,issuetype,status,labels,issuelinks,subtasks,updated"
        return self._request("GET",f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}?fields={fields}")
    def me(self):
        return self._request("GET", "/rest/api/3/myself")
    def comments(self,key):
        result=[]; start=0
        while True:
            p=self._request("GET",f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}/comment?startAt={start}&maxResults=100")
            values=p.get("comments")
            if not isinstance(values,list): raise RuntimeError("malformed comment page")
            total=p.get("total"); reported=p.get("startAt")
            if type(total) is not int or total < 0 or type(reported) is not int or reported != start:
                raise RuntimeError("malformed comment pagination metadata")
            if len(values)>100 or start+len(values)>total: raise RuntimeError("malformed comment pagination page")
            result.extend(values); start+=len(values)
            if start==total: return result
            if not values: raise RuntimeError("incomplete comment pagination")
    def page(self,page_id): return self._request("GET",f"/wiki/api/v2/pages/{urllib.parse.quote(str(page_id),safe='')}?body-format=storage")
    def update_labels(self,key,add=None,remove=None):
        operations=[{"add":label} for label in dict.fromkeys(add or [])]
        operations += [{"remove":label} for label in dict.fromkeys(remove or [])]
        self._request("PUT",f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}",{"update":{"labels":operations}})
    def transition(self,key,status_name):
        issue=self.issue(key); current=issue.get("fields",{}).get("status",{}).get("name")
        if current==status_name:return
        path=f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}/transitions"
        choices=self._request("GET",path).get("transitions",[])
        matches=[x for x in choices if x.get("to",{}).get("name")==status_name]
        if len(matches)!=1: raise RuntimeError("transition missing or ambiguous")
        self._request("POST",path,{"transition":{"id":matches[0]["id"]}})
    def add_comment(self,key,value):
        p=self._request("POST",f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}/comment",{"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":value}]}]}})
        return str(p["id"])
    def edit_comment(self,key,comment_id,value):
        return self._request("PUT",f"/rest/api/3/issue/{urllib.parse.quote(key,safe='')}/comment/{urllib.parse.quote(str(comment_id),safe='')}",{"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":value}]}]}})
