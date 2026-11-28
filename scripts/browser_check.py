"""Headless Chrome acceptance against an explicitly identified audit Compose project."""
import argparse
import subprocess
import uuid
from playwright.sync_api import sync_playwright


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("project")
    project = parser.parse_args().project
    if not project.startswith("rh-audit-"):
        parser.error("use an isolated rh-audit-* project")
    port = subprocess.check_output(["docker", "compose", "-p", project, "port", "frontend", "3000"], text=True).strip()
    if port != "127.0.0.1:8080":
        raise RuntimeError(f"unexpected dashboard mapping: {port}")
    with sync_playwright() as runner:
        browser = runner.chromium.launch(channel="chrome")
        page = browser.new_page()
        page.goto("http://127.0.0.1:8080/operations", wait_until="domcontentloaded")
        page.wait_for_function("document.body.innerText.includes('3/3 nodes responding')")
        key = "browser-" + uuid.uuid4().hex
        value = "verified-by-browser"
        page.get_by_placeholder("e.g., user:1234").first.fill(key)
        page.get_by_placeholder("e.g., JSON data or any string").fill(value)
        with page.expect_response(lambda res: res.url.endswith("/set") and res.request.method == "POST") as write:
            page.get_by_role("button", name="Set Value").click()
        if write.value.json().get("durable") is not True:
            raise RuntimeError("dashboard write was not durable")
        page.get_by_placeholder("e.g., user:1234").last.fill(key)
        with page.expect_response(lambda res: "/get?key=" in res.url) as read:
            page.get_by_role("button", name="Get Value").click()
        if read.value.json().get("value") != value:
            raise RuntimeError("dashboard read differed")
        page.get_by_text(value, exact=True).first.wait_for()
        print("PASS React write/read", key, flush=True)
        page.goto("http://127.0.0.1:8080/dashboard", wait_until="domcontentloaded")
        page.get_by_text("Quorum held", exact=True).first.wait_for()
        print("PASS dashboard quorum and topology", flush=True)
        import os
        graf = browser.new_page()
        login = graf.request.post("http://localhost:3001/login", data={"user": "admin", "password": os.environ.get("GRAFANA_PASSWORD", "admin")})
        if not login.ok: raise RuntimeError(f"Grafana login: {login.status}")
        graf.goto("http://localhost:3001/d/raft-replication/raft-log-replication", wait_until="domcontentloaded")
        graf.get_by_text("Replication Lag per Peer", exact=True).first.wait_for()
        print("PASS Grafana panel rendered", flush=True)
        browser.close()

if __name__ == "__main__":
    main()
