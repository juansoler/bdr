"use client";

import { useEffect, useRef } from "react";

/**
 * Polling helper that:
 * - skips ticks when the tab is hidden (`document.hidden`),
 * - triggers an immediate refresh when the tab becomes visible again,
 * - prevents overlapping in-flight executions.
 */
export function usePolling(
  fn: () => void | Promise<void>,
  intervalMs: number,
  enabled = true,
) {
  const fnRef = useRef(fn);
  const inFlight = useRef(false);

  useEffect(() => {
    fnRef.current = fn;
  }, [fn]);

  useEffect(() => {
    if (!enabled || intervalMs <= 0) return;

    const run = () => {
      if (document.hidden || inFlight.current) return;
      inFlight.current = true;
      Promise.resolve()
        .then(() => fnRef.current())
        .finally(() => {
          inFlight.current = false;
        });
    };

    const id = window.setInterval(run, intervalMs);
    const onVisibility = () => {
      if (!document.hidden) run();
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.clearInterval(id);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [intervalMs, enabled]);
}
