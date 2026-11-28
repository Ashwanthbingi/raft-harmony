"""Exercise only freshly launched local binaries and private data directories."""
import argparse
import contextlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time
from urllib.error import URLError
from urllib.request import Request, urlopen
from uuid import uuid4


def reserve_ports(count):
    with contextlib.ExitStack() as stack:
        ports = []
        for _ in range(count):
            sock = stack.enter_context(socket.socket())
            sock.bind(("127.0.0.1", 0))
            ports.append(sock.getsockname()[1])
        return ports


def fetch(url, body=None):
    data = None if body is None else json.dumps(body).encode()
    request = Request(url, data=data, headers={"Content-Type": "application/json"})
    with urlopen(request, timeout=12) as response:
        return json.load(response)


def wait(label, check, seconds=60):
    deadline = time.monotonic() + seconds
    last = None
    while time.monotonic() < deadline:
        try:
            last = check()
            if last:
                print("PASS", label, flush=True)
                return last
        except (OSError, URLError, ValueError) as err:
            last = err
        time.sleep(.25)
    raise RuntimeError(f"{label}: {last!r}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path, help="go build -o <path> ./cmd/node")
    parser.add_argument("--dashboard", type=Path, help="optional Node-server .output/server/index.mjs; requires Chrome and playwright")
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    dashboard = args.dashboard.resolve(strict=True) if args.dashboard else None
    ports = reserve_ports(7)
    names = ["node1", "node2", "node3"]
    urls = {name: f"http://127.0.0.1:{ports[pos]}" for pos, name in enumerate(names)}
    peers = {name: f"127.0.0.1:{ports[pos + 3]}" for pos, name in enumerate(names)}
    children = {}
    created = Path(tempfile.mkdtemp(prefix="raft-native-audit-"))
    print("Private test data and process logs:", created, flush=True)
    with contextlib.ExitStack() as stack:
        def stop(name):
            child = children.pop(name, None)
            if child is not None:
                if child.poll() is None:
                    child.kill()
                child.wait(timeout=15)

        def launch(name, command, env=None):
            if name in children:
                raise RuntimeError(f"duplicate test child: {name}")
            log = stack.enter_context((created / (name + ".log")).open("ab"))
            children[name] = subprocess.Popen(command, cwd=created, stdout=log, stderr=subprocess.STDOUT, env=env)
            stack.callback(stop, name)

        def start(name):
            launch(name, [str(binary), "-id=" + name, "-http_addr=" + urls[name].split("//")[1],
                          "-raft_addr=" + peers[name], "-advertise_addr=" + peers[name],
                          "-peers=" + ",".join(peers[other] for other in names if other != name),
                          "-data_dir=" + str(created / name), "-enable-chaos=false"])

        def leader():
            live = [name for name in names if name in children]
            elected = []
            for name in live:
                if children[name].poll() is not None:
                    raise RuntimeError(f"owned process {name} exited; inspect {created}")
                raft = fetch(urls[name] + "/api/node")["raft"]
                if raft["nodeId"] != name or raft["raftAddr"] != peers[name]:
                    raise RuntimeError("unexpected node identity or address")
                if raft["isLeader"]:
                    elected.append(name)
            return elected[0] if len(elected) == 1 else None

        key = "native-" + uuid4().hex
        def write(name, value):
            receipt = fetch(urls[name] + "/set", {"key": key, "value": value})
            if not receipt.get("durable") or receipt.get("index", 0) < 1:
                raise RuntimeError(f"invalid write receipt: {receipt}")
            print(f"PASS {name} committed index={receipt['index']} term={receipt['term']}", flush=True)

        def converged(value):
            return all(fetch(url + "/get?key=" + key).get("value") == value for url in urls.values())

        for name in names:
            start(name)
        old = wait("one elected leader", leader)
        write(old, "before")
        wait("three local copies", lambda: converged("before"))
        stop(old)
        fresh = wait("surviving majority elects another leader", leader)
        write(fresh, "after")
        start(old)
        wait("crashed leader catches up", lambda: converged("after"))
        for name in names:
            stop(name)
        for name in names:
            start(name)
        wait("all three databases survive abrupt restart", lambda: converged("after"))
        fresh = wait("one new quorum leader", leader)
        strong = fetch(urls[fresh] + "/get?key=" + key + "&consistency=linearizable")
        if not strong.get("linearizable") or strong.get("value") != "after":
            raise RuntimeError(f"strong read mismatch: {strong}")
        print("PASS quorum read after restart", flush=True)
        if dashboard:
            from playwright.sync_api import sync_playwright
            env = dict(os.environ, HOST="127.0.0.1", PORT=str(ports[6]), RAFT_NODES=",".join(name + "=" + urls[name] for name in names))
            launch("frontend", [shutil.which("node") or "node", str(dashboard)], env)
            origin = "http://127.0.0.1:" + str(ports[6])
            def ready():
                with urlopen(origin + "/operations", timeout=3) as res:
                    return res.status == 200
            wait("production frontend serves operations", ready)
            with sync_playwright() as runner:
                browser = runner.chromium.launch(channel="chrome")
                page = browser.new_page()
                page.goto(origin + "/operations", wait_until="domcontentloaded")
                page.wait_for_function("document.body.innerText.includes('3/3 nodes responding')")
                browser_key = "browser-" + uuid4().hex
                page.get_by_placeholder("e.g., user:1234").first.fill(browser_key)
                page.get_by_placeholder("e.g., JSON data or any string").fill("from-react")
                with page.expect_response(lambda res: res.url.endswith("/set") and res.request.method == "POST") as reply:
                    page.get_by_role("button", name="Set Value").click()
                if reply.value.json().get("durable") is not True:
                    raise RuntimeError("browser write not durable")
                page.get_by_placeholder("e.g., user:1234").last.fill(browser_key)
                page.get_by_role("button", name="Get Value").click()
                page.get_by_text("from-react", exact=True).first.wait_for()
                page.goto(origin + "/dashboard", wait_until="domcontentloaded")
                page.get_by_text("Quorum held", exact=True).first.wait_for()
                browser.close()
                print("PASS final React bundle: real write, read and quorum display", flush=True)


if __name__ == "__main__":
    main()
