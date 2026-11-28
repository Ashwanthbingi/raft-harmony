import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { probeCluster } from "../src/lib/api.ts";

test("probe distinguishes a reachable follower, leader, and failed HTTP endpoint", async () => {
  const servers = [];
  try {
    for (const role of ["Follower", "Leader", "Unavailable"]) {
      const server = createServer((_request, response) => {
        response.writeHead(role === "Unavailable" ? 503 : 200, {
          "content-type": "application/json",
        });
        response.end(
          JSON.stringify({
            raft: { nodeId: role, state: role, isLeader: role === "Leader", term: 2 },
          }),
        );
      });
      await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
      servers.push({ role, server });
    }
    const result = await probeCluster(
      servers.map(({ role, server }) => ({
        id: role,
        baseUrl: `http://127.0.0.1:${server.address().port}`,
      })),
    );
    assert.equal(result.leader.id, "Leader");
    assert.equal(result.reachable, 2);
    assert.equal(result.nodes[2].status, "unreachable");
  } finally {
    await Promise.all(servers.map(({ server }) => new Promise((resolve) => server.close(resolve))));
  }
});
