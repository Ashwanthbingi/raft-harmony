import { useEffect, useRef, useState } from "react";

/**
 * Client-side time series over values the backend actually reported.
 *
 * Why this exists: the dashboard's charts previously drew `Math.sin(i)` curves.
 * A Raft node exposes levels and cumulative counters, not history, and this
 * project has no time-series database in the browser path — so the honest way
 * to draw a line is to record the real values as they are observed and plot
 * those. Every point below is a measurement taken at a known instant; nothing
 * is interpolated, smoothed or back-filled, and a chart with fewer than two
 * samples renders as "collecting" rather than as a flat line at zero.
 */

export interface Sample {
  /** Epoch milliseconds at which the value was observed. */
  t: number;
  v: number;
}

/**
 * Appends a sample each time `at` changes — i.e. once per successful poll.
 * Keying on the observation timestamp rather than on the value means a value
 * that stays constant still produces points, so a flat line means "genuinely
 * unchanged" instead of "stopped updating".
 */
export function useSeries(
  value: number | null | undefined,
  at: number | null | undefined,
  max = 60,
): Sample[] {
  const [samples, setSamples] = useState<Sample[]>([]);
  const lastAt = useRef<number | null>(null);

  useEffect(() => {
    if (at == null || value == null || !Number.isFinite(value)) return;
    if (lastAt.current === at) return;
    lastAt.current = at;

    setSamples((prev) => {
      const next = [...prev, { t: at, v: value }];
      return next.length > max ? next.slice(next.length - max) : next;
    });
  }, [value, at, max]);

  return samples;
}

/**
 * Per-second rate of a monotonically increasing counter, measured across the
 * samples actually collected.
 *
 * Returns null until there are two samples spanning real time — a rate cannot
 * be known from a single observation, and showing 0 would be a fabrication.
 * A decrease (node restart, counter reset) also returns null rather than a
 * negative rate.
 */
export function rateOf(samples: Sample[], windowMs = 15_000): number | null {
  if (samples.length < 2) return null;

  const newest = samples[samples.length - 1];
  const cutoff = newest.t - windowMs;

  // Oldest sample still inside the window, falling back to the oldest we have.
  let oldest = samples[0];
  for (const s of samples) {
    if (s.t >= cutoff) {
      oldest = s;
      break;
    }
  }

  const dt = (newest.t - oldest.t) / 1000;
  if (dt <= 0) return null;

  const dv = newest.v - oldest.v;
  if (dv < 0) return null;

  return dv / dt;
}
