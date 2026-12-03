"use client";

import { useState } from "react";
import { api, type Agent } from "@/lib/api";
import { Button, ErrorBox, Field } from "./ui";
import { Modal } from "./Modal";

// Diálogo de eliminación definitiva: exige revocar antes y teclear el
// hostname para habilitar la acción.
export function DeleteAgentModal({
  token,
  agent,
  onClose,
  onDone,
}: {
  token: string;
  agent: Agent;
  onClose: () => void;
  onDone: () => void | Promise<void>;
}) {
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const confirmed = confirm.trim().toLowerCase() === agent.hostname.toLowerCase();

  async function remove() {
    setBusy(true);
    setError(null);
    try {
      await api(`/api/v1/admin/agents/${agent.id}/delete`, token, {
        method: "DELETE",
      });
      await onDone();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not delete the agent.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal kicker="Destructive action" title="Delete agent" onClose={onClose}>
      <div className="mt-6 space-y-5">
        <div className="border border-danger/30 bg-danger/5 p-4 text-sm leading-relaxed text-slate-300">
          <span className="font-mono text-danger">{agent.hostname}</span> will be removed from the
          inventory along with its repository credential, inventory, schedule and open alerts.
          Previous jobs and backups are kept as an audit trail. The operation is recorded in the
          audit log and cannot be undone.
        </div>

        <Field
          label={`Confirm by typing «${agent.hostname}»`}
          hint="Type the exact hostname to enable the button."
        >
          <input
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            placeholder={agent.hostname}
            autoComplete="off"
            spellCheck={false}
            className="w-full rounded-sm border border-danger/40 bg-ink-950/70 px-3 py-2.5 font-mono text-sm text-slate-100 placeholder:text-slate-600 transition focus:border-danger/70 focus:outline-none focus:ring-1 focus:ring-danger/30"
          />
        </Field>

        {error ? <ErrorBox message={error} /> : null}

        <div className="flex items-center justify-end gap-2 border-t border-ink-700 pt-5">
          <Button variant="quiet" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="danger" onClick={remove} loading={busy} disabled={!confirmed}>
            Delete agent
          </Button>
        </div>
      </div>
    </Modal>
  );
}
