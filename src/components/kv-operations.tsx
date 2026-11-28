import { motion } from "framer-motion";
import { AlertCircle, Check, Copy, Loader2, Trash2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";

import { useClusterContext } from "@/components/cluster-provider";
import { UNKNOWN, fmtMs } from "@/components/telemetry";
import { ApiError, kvDelete, kvGet, kvSet } from "@/lib/api";
import type { NodeDescriptor } from "@/lib/cluster-config";
import type { GetResult, WriteResult } from "@/lib/raft-types";

/**
 * The key-value console.
 *
 * Writes go through the leader and wait for the entry to be committed *and*
 * applied, so a success here means the value is durable on a majority — not
 * merely accepted. Reads are served from one node's local state machine, which
 * is only guaranteed current on the leader; when a follower answers, that is
 * stated rather than hidden.
 */

/** Turns a typed backend refusal into something a human can act on. */
function explain(err: unknown): { title: string; detail: string } {
  if (!(err instanceof ApiError)) {
    return { title: "Unexpected error", detail: err instanceof Error ? err.message : String(err) };
  }
  switch (err.code) {
    case "NOT_LEADER":
      return {
        title: "Not the leader",
        detail: err.leaderId
          ? `That node is a follower and redirected to ${err.leaderId}, which also refused.`
          : "That node is a follower and cannot accept writes.",
      };
    case "NO_LEADER":
      return {
        title: "No leader elected",
        detail:
          "The cluster has no leader right now, so writes cannot be committed. Wait for an election to finish.",
      };
    case "NOT_APPLIED":
      return {
        title: "Commit not confirmed",
        detail:
          "The entry was appended but the leader could not confirm it was applied in time. It may still commit.",
      };
    case "INVALID_KEY":
      return { title: "Invalid key", detail: err.message };
    case "INVALID_VALUE":
      return { title: "Invalid value", detail: err.message };
    case "TIMEOUT":
    case "UNREACHABLE":
      return { title: "Cluster unreachable", detail: err.message };
    default:
      return { title: err.code.replace(/_/g, " ").toLowerCase(), detail: err.message };
  }
}

export function KVOperations() {
  const { writeTarget, probe, leader, nodes } = useClusterContext();

  const [key, setKey] = useState("");
  const [value, setValue] = useState("");
  const [writeBusy, setWriteBusy] = useState<null | "set" | "delete">(null);
  const [writeResult, setWriteResult] = useState<
    | { kind: "set"; res: WriteResult }
    | { kind: "delete"; res: WriteResult }
    | { kind: "error"; title: string; detail: string }
    | null
  >(null);

  const [getKey, setGetKey] = useState("");
  const [readFrom, setReadFrom] = useState<string>("");
  const [getBusy, setGetBusy] = useState(false);
  const [getResult, setGetResult] = useState<
    { kind: "ok"; res: GetResult } | { kind: "error"; title: string; detail: string } | null
  >(null);
  const [copied, setCopied] = useState(false);

  const online = (probe?.nodes ?? []).filter((n) => n.status === "online");
  const readNode: NodeDescriptor | null = (() => {
    if (readFrom) {
      const picked = nodes.find((n) => n.id === readFrom);
      if (picked) return picked;
    }
    if (leader) return { id: leader.id, baseUrl: leader.baseUrl };
    return online.length ? { id: online[0].id, baseUrl: online[0].baseUrl } : null;
  })();

  const canWrite = writeTarget.all.length > 0;

  const handleSet = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!key.trim() || !value.length) return;

    setWriteBusy("set");
    try {
      const res = await kvSet(writeTarget, key.trim(), value);
      setWriteResult({ kind: "set", res });
      toast.success(`Committed ${key.trim()}`, {
        description: `index ${res.index} · term ${res.term} · ${fmtMs(res.latencyMs)} to commit and apply`,
      });
      setKey("");
      setValue("");
    } catch (err) {
      const e2 = explain(err);
      setWriteResult({ kind: "error", ...e2 });
      toast.error(e2.title, { description: e2.detail });
    } finally {
      setWriteBusy(null);
    }
  };

  const handleDelete = async () => {
    if (!key.trim()) return;
    setWriteBusy("delete");
    try {
      const res = await kvDelete(writeTarget, key.trim());
      setWriteResult({ kind: "delete", res });
      if (res.existed) {
        toast.success(`Deleted ${res.key}`, {
          description: `index ${res.index} · term ${res.term} · ${fmtMs(res.latencyMs)}`,
        });
      } else {
        // The delete still replicated — it just removed nothing. Saying
        // "deleted" would misrepresent the state machine.
        toast.info(`No such key: ${res.key}`, {
          description: `A tombstone was replicated at index ${res.index}; the key did not exist.`,
        });
      }
      setKey("");
    } catch (err) {
      const e2 = explain(err);
      setWriteResult({ kind: "error", ...e2 });
      toast.error(e2.title, { description: e2.detail });
    } finally {
      setWriteBusy(null);
    }
  };

  const handleGet = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!getKey.trim() || !readNode) return;

    setGetBusy(true);
    try {
      const res = await kvGet(readNode, getKey.trim());
      setGetResult({ kind: "ok", res });
    } catch (err) {
      const e2 = explain(err);
      setGetResult({ kind: "error", ...e2 });
      toast.error(e2.title, { description: e2.detail });
    } finally {
      setGetBusy(false);
    }
  };

  const copyToClipboard = (text: string) => {
    navigator.clipboard.writeText(text);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  return (
    <div className="grid gap-6 lg:grid-cols-2">
      {/* Write path ------------------------------------------------------ */}
      <motion.div
        initial={{ opacity: 0, y: 10 }}
        animate={{ opacity: 1, y: 0 }}
        transition={{ type: "spring", stiffness: 120, damping: 20 }}
        className="card-elevated p-6"
      >
        <div className="mb-4">
          <h3 className="text-display text-[15px] font-semibold tracking-tight">Set Key-Value</h3>
          <p className="mt-1 text-[12px] text-muted-foreground">
            {leader
              ? `Routed to the leader (${leader.id}); returns once the entry is committed and applied.`
              : "No leader is currently elected — writes will be refused until one is."}
          </p>
        </div>

        <form onSubmit={handleSet} className="space-y-4">
          <div>
            <label className="block text-[12px] font-medium text-muted-foreground mb-2">Key</label>
            <input
              type="text"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              placeholder="e.g., user:1234"
              className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-[13px] outline-none focus:border-primary focus:ring-1 focus:ring-primary"
              disabled={writeBusy !== null}
            />
          </div>

          <div>
            <label className="block text-[12px] font-medium text-muted-foreground mb-2">
              Value
            </label>
            <textarea
              value={value}
              onChange={(e) => setValue(e.target.value)}
              placeholder="e.g., JSON data or any string"
              rows={3}
              className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-[13px] outline-none focus:border-primary focus:ring-1 focus:ring-primary"
              disabled={writeBusy !== null}
            />
          </div>

          <div className="flex gap-2">
            <button
              type="submit"
              disabled={writeBusy !== null || !canWrite || !key.trim() || !value.length}
              className="flex-1 rounded-lg bg-primary px-4 py-2 text-[13px] font-medium text-background transition-colors hover:bg-primary/90 disabled:opacity-50 disabled:cursor-not-allowed flex items-center justify-center gap-2"
            >
              {writeBusy === "set" ? (
                <>
                  <Loader2 className="h-4 w-4 animate-spin" />
                  Committing…
                </>
              ) : (
                "Set Value"
              )}
            </button>
            <button
              type="button"
              onClick={handleDelete}
              disabled={writeBusy !== null || !canWrite || !key.trim()}
              title="Replicate a delete for this key"
              className="rounded-lg border border-border px-3 py-2 text-[13px] font-medium text-muted-foreground transition-colors hover:border-destructive/40 hover:text-destructive disabled:opacity-50 disabled:cursor-not-allowed flex items-center gap-2"
            >
              {writeBusy === "delete" ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Trash2 className="h-4 w-4" />
              )}
              Delete
            </button>
          </div>
        </form>

        {writeResult && (
          <motion.div
            initial={{ opacity: 0, y: -4 }}
            animate={{ opacity: 1, y: 0 }}
            className={`mt-4 rounded-lg p-3 flex gap-3 ${
              writeResult.kind === "error"
                ? "bg-destructive/10 text-destructive"
                : "bg-success/10 text-success"
            }`}
          >
            {writeResult.kind === "error" ? (
              <AlertCircle className="h-4 w-4 shrink-0 mt-0.5" />
            ) : (
              <Check className="h-4 w-4 shrink-0 mt-0.5" />
            )}
            <div className="min-w-0">
              {writeResult.kind === "error" ? (
                <>
                  <div className="text-[12px] font-medium capitalize">{writeResult.title}</div>
                  <div className="text-[11px] opacity-90 mt-0.5">{writeResult.detail}</div>
                </>
              ) : (
                <>
                  <div className="text-[12px] font-medium">
                    {writeResult.kind === "delete"
                      ? writeResult.res.existed
                        ? "Deleted"
                        : "Replicated (key did not exist)"
                      : "Committed and applied"}
                  </div>
                  <div className="text-[11px] opacity-90 mt-0.5 font-mono">
                    {writeResult.res.key} · index {writeResult.res.index} · term{" "}
                    {writeResult.res.term} · {fmtMs(writeResult.res.latencyMs)} · via{" "}
                    {writeResult.res.nodeId}
                  </div>
                </>
              )}
            </div>
          </motion.div>
        )}
      </motion.div>

      {/* Read path ------------------------------------------------------- */}
      <motion.div
        initial={{ opacity: 0, y: 10 }}
        animate={{ opacity: 1, y: 0 }}
        transition={{ type: "spring", stiffness: 120, damping: 20, delay: 0.1 }}
        className="card-elevated p-6"
      >
        <div className="mb-4">
          <h3 className="text-display text-[15px] font-semibold tracking-tight">Get Key Value</h3>
          <p className="mt-1 text-[12px] text-muted-foreground">
            Reads are served from the chosen node's local state machine.
          </p>
        </div>

        <form onSubmit={handleGet} className="space-y-4">
          <div>
            <label className="block text-[12px] font-medium text-muted-foreground mb-2">Key</label>
            <input
              type="text"
              value={getKey}
              onChange={(e) => setGetKey(e.target.value)}
              placeholder="e.g., user:1234"
              className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-[13px] outline-none focus:border-primary focus:ring-1 focus:ring-primary"
              disabled={getBusy}
            />
          </div>

          <div>
            <label className="block text-[12px] font-medium text-muted-foreground mb-2">
              Read from
            </label>
            <select
              value={readFrom}
              onChange={(e) => setReadFrom(e.target.value)}
              disabled={getBusy}
              className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-[13px] outline-none focus:border-primary focus:ring-1 focus:ring-primary"
            >
              <option value="">{leader ? `Leader (${leader.id})` : "First responding node"}</option>
              {online.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.id} — {n.snapshot.raft.state}
                </option>
              ))}
            </select>
          </div>

          <button
            type="submit"
            disabled={getBusy || !getKey.trim() || !readNode}
            className="w-full rounded-lg bg-primary px-4 py-2 text-[13px] font-medium text-background transition-colors hover:bg-primary/90 disabled:opacity-50 disabled:cursor-not-allowed flex items-center justify-center gap-2"
          >
            {getBusy ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                Fetching…
              </>
            ) : (
              "Get Value"
            )}
          </button>
        </form>

        {!readNode && (
          <div className="mt-4 rounded-lg bg-destructive/10 p-3 text-[12px] text-destructive">
            No node is reachable, so no read can be served.
          </div>
        )}

        {getResult && (
          <motion.div
            initial={{ opacity: 0, y: -4 }}
            animate={{ opacity: 1, y: 0 }}
            className={`mt-4 rounded-lg p-3 flex gap-3 ${
              getResult.kind === "error"
                ? "bg-destructive/10"
                : getResult.res.found
                  ? "bg-success/10"
                  : "bg-surface border border-border"
            }`}
          >
            {getResult.kind === "error" ? (
              <AlertCircle className="h-4 w-4 shrink-0 mt-0.5 text-destructive" />
            ) : getResult.res.found ? (
              <Check className="h-4 w-4 shrink-0 mt-0.5 text-success" />
            ) : (
              <AlertCircle className="h-4 w-4 shrink-0 mt-0.5 text-muted-foreground" />
            )}

            <div className="flex-1 min-w-0">
              {getResult.kind === "error" ? (
                <>
                  <div className="text-[12px] font-medium capitalize text-destructive">
                    {getResult.title}
                  </div>
                  <div className="text-[11px] opacity-90 mt-0.5 text-muted-foreground">
                    {getResult.detail}
                  </div>
                </>
              ) : (
                <>
                  <div
                    className={`text-[12px] font-medium ${
                      getResult.res.found ? "text-success" : "text-muted-foreground"
                    }`}
                  >
                    {getResult.res.found ? "Found" : "Key not present"}
                  </div>

                  {getResult.res.found ? (
                    <div className="mt-2 rounded bg-surface p-2 font-mono text-[11px] break-all relative group">
                      {getResult.res.value}
                      <button
                        onClick={() => copyToClipboard(getResult.res.value)}
                        className="absolute right-2 top-2 p-1 opacity-0 group-hover:opacity-100 transition-opacity bg-surface-elevated rounded"
                        title="Copy value"
                      >
                        {copied ? (
                          <Check className="h-3 w-3 text-success" />
                        ) : (
                          <Copy className="h-3 w-3 text-muted-foreground hover:text-foreground" />
                        )}
                      </button>
                    </div>
                  ) : (
                    <div className="mt-0.5 text-[11px] text-muted-foreground">
                      The node answered; this key has no value in its state machine.
                    </div>
                  )}

                  <div className="mt-2 text-[10.5px] text-muted-foreground font-mono">
                    {getResult.res.servedBy || UNKNOWN} · applied through{" "}
                    {getResult.res.lastApplied} · {fmtMs(getResult.res.latencyMs)}
                  </div>
                  {!getResult.res.linearizable && (
                    <div className="mt-1 text-[10.5px] text-warning">
                      Local read — not quorum-confirmed; this value may be stale.
                    </div>
                  )}
                </>
              )}
            </div>
          </motion.div>
        )}
      </motion.div>
    </div>
  );
}
