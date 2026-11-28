"""Operate only on an explicitly named, disposable local Compose test project."""
import argparse
import json
import re
import subprocess
import time
import uuid
import urllib.error
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("project", help="already running isolated rh-audit-* project")
    project = parser.parse_args().project
    if not re.fullmatch(r"rh-audit-[a-z0-9-]+", project):
        parser.error("refusing non-audit project")
    compose = ["docker", "compose", "-p", project, "-f", "docker-compose.yml", "-f", "docker-compose-monitoring.yml"]
    nodes = {f"node{number}": f"http://127.0.0.1:{8000+number}" for number in range(1, 4)}
    def cmd(*args):
        subprocess.run([*compose, *args], check=True)
    def fetch(url, body=None):
        req = urllib.request.Request(url, data=None if body is None else json.dumps(body).encode(), headers={"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=14) as response:
            return json.load(response)
    def until(label, operation, seconds=50):
        deadline = time.monotonic()+seconds
        last = None
        while time.monotonic()<deadline:
            try:
                last = operation()
                if last:
                    print("PASS", label, flush=True)
                    return last
            except (OSError, ValueError) as exc:
                last = exc
            time.sleep(.4)
        raise RuntimeError(f"{label}: {last!r}")
    for number, name in enumerate(nodes,1):
        endpoint = subprocess.check_output([*compose,"port",name,"8000"], text=True).strip()
        if endpoint != f"127.0.0.1:{8000+number}":
            raise RuntimeError(f"unexpected port mapping: {name} {endpoint}")
        if fetch(nodes[name]+"/api/node")["raft"]["nodeId"]!=name:
            raise RuntimeError(f"wrong process at {endpoint}")
    def leader(excluded=None):
        votes = [name for name,url in nodes.items() if name!=excluded and fetch(url+"/api/node")["raft"]["isLeader"]]
        return votes[0] if len(votes)==1 else None
    def write(name,key,value):
        response=fetch(nodes[name]+"/set",{"key":key,"value":value})
        if response.get("durable") is not True or response.get("index",0)<1:
            raise RuntimeError(f"write not durable: {response!r}")
        print(f"PASS {name}: durable index {response['index']} term {response['term']}",flush=True)
    def reads(key,value):
        return all(fetch(url+"/get?key="+key).get("value")==value for url in nodes.values())
    token=uuid.uuid4().hex
    key="acceptance-"+token
    old=until("one elected leader",leader)
    write(old,key,"before")
    until("all three local reads match",lambda: reads(key,"before"))
    response=fetch(nodes[old]+"/get?key="+key+"&consistency=linearizable")
    if not response["linearizable"] or response["value"]!="before": raise RuntimeError(response)
    cmd("stop",old)
    try:
        fresh=until("different leader with one stopped",lambda: leader(old))
        write(fresh,key,"after")
    finally:
        cmd("start",old)
    until("restarted leader caught up",lambda: reads(key,"after"))
    cmd("down")
    cmd("up","-d","--wait","--wait-timeout","180")
    until("new containers retained all three state machines",lambda: reads(key,"after"))
    until("leader elected after full recreation",leader)
    def metric():
        query=urllib.parse.urlencode({"query":'sum(up{job="raft-cluster"})'})
        result=fetch("http://127.0.0.1:9090/api/v1/query?"+query)["data"]["result"]
        return result and float(result[0]["value"][1])==3
    until("three Prometheus targets up",metric,120)
    until("Grafana database healthy",lambda:fetch("http://127.0.0.1:3001/api/health")["database"]=="ok")
    print("Audit key retained:",key)

if __name__=="__main__":
    main()
