import { createServerFn } from "@tanstack/react-start";

/**
 * Where the cluster lives, resolved at *runtime* rather than at build time.
 *
 * Why this file exists: the previous implementation read
 * `import.meta.env.VITE_RAFT_NODES`, which Vite inlines into the client bundle
 * during `vite build`. In Docker that means the addresses are frozen at image
 * build time, so the same image cannot be pointed at a different cluster and a
 * compose-level env var has no effect at all. `createServerFn` runs on the
 * Nitro server on every request, so `RAFT_NODES` can be set in
 * docker-compose.yml (or the shell) and take effect immediately.
 *
 * The build-time variable is still honoured as a fallback so existing setups
 * keep working, and hardcoded localhost defaults are the last resort for
 * `npm run dev` with no configuration at all.
 */

export interface NodeDescriptor {
  /** Must match the `-id` flag the node process was started with. */
  id: string;
  /** Origin of the node's HTTP API, e.g. "http://localhost:8001". */
  baseUrl: string;
}

export interface ClusterConfig {
  nodes: NodeDescriptor[];
  /** Where the values above came from — surfaced in the UI so a misconfigured
   *  deployment is diagnosable without reading the server logs. */
  source: "RAFT_NODES" | "VITE_RAFT_NODES" | "default";
}

const DEFAULT_SPEC =
  "node1=http://localhost:8001,node2=http://localhost:8002,node3=http://localhost:8003";

/**
 * Parses "node1=http://host:8001,node2=http://host:8002".
 *
 * The bare form "http://host:8001,http://host:8002" is also accepted and ids
 * are derived positionally. Note the old parser split each entry on ":" and so
 * mangled anything containing a scheme — "http://localhost:8001" became host
 * "http" and port NaN. That is the bug this function replaces.
 */
export function parseNodeSpec(spec: string): NodeDescriptor[] {
  const nodes: NodeDescriptor[] = [];

  for (const [i, rawEntry] of spec.split(",").entries()) {
    const entry = rawEntry.trim();
    if (!entry) continue;

    // Split on the FIRST "=" only: the id cannot contain one, the URL might.
    const eq = entry.indexOf("=");
    let id = "";
    let urlPart = entry;
    if (eq > 0) {
      id = entry.slice(0, eq).trim();
      urlPart = entry.slice(eq + 1).trim();
    }

    if (!/^https?:\/\//i.test(urlPart)) urlPart = `http://${urlPart}`;

    let origin: string;
    try {
      const parsed = new URL(urlPart);
      if (
        parsed.username ||
        parsed.password ||
        parsed.pathname !== "/" ||
        parsed.search ||
        parsed.hash
      )
        continue;
      origin = parsed.origin;
    } catch {
      continue; // An unparseable entry is dropped rather than half-guessed.
    }

    const nodeId = id || `node${i + 1}`;
    if (!nodes.some((n) => n.id === nodeId || n.baseUrl === origin))
      nodes.push({ id: nodeId, baseUrl: origin });
  }

  return nodes;
}

/** Reads the cluster layout from the server process environment. */
export const getClusterConfig = createServerFn({ method: "GET" }).handler(
  async (): Promise<ClusterConfig> => {
    const runtime = process.env.RAFT_NODES?.trim();
    if (runtime) {
      const nodes = parseNodeSpec(runtime);
      return { nodes, source: "RAFT_NODES" };
    }

    const buildTime = process.env.VITE_RAFT_NODES?.trim();
    if (buildTime) {
      const nodes = parseNodeSpec(buildTime);
      return { nodes, source: "VITE_RAFT_NODES" };
    }

    return { nodes: parseNodeSpec(DEFAULT_SPEC), source: "default" };
  },
);

/**
 * Client-side fallback, used only if the server function is unreachable (for
 * example when the app is served as static files with no Nitro server).
 */
export function fallbackClusterConfig(): ClusterConfig {
  const raw = import.meta.env.VITE_RAFT_NODES?.trim() ?? "";
  if (raw) {
    const nodes = parseNodeSpec(raw);
    return { nodes, source: "VITE_RAFT_NODES" };
  }
  return { nodes: parseNodeSpec(DEFAULT_SPEC), source: "default" };
}
