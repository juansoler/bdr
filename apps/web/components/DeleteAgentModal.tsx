"use client";

import { useState } from "react";
import { api, type Agent } from "@/lib/api";
import { useT } from "@/lib/language-context";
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
  const t = useT();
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
      setError(err instanceof Error ? err.message : t("Could not delete the agent.", "No se pudo eliminar el equipo."));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      kicker={t("Destructive action", "Acción destructiva")}
      title={t("Delete agent", "Eliminar equipo")}
      onClose={onClose}
    >
      <div className="mt-6 space-y-5">
        <div className="border border-danger/30 bg-danger/5 p-4 text-sm leading-relaxed text-slate-300">
          <span className="font-mono text-danger">{agent.hostname}</span>{" "}
          {t(
            "will be removed from the inventory along with its repository credential, inventory, schedule and open alerts. Previous jobs and backups are kept as an audit trail. The operation is recorded in the audit log and cannot be undone.",
            "se eliminará del inventario junto con sus credenciales de repositorio, su inventario, su programación y las alertas abiertas. Los trabajos y las copias de seguridad anteriores se conservan como registro de auditoría. La operación queda registrada en el registro de auditoría y no se puede deshacer.",
          )}
        </div>

        <Field
          label={t(`Confirm by typing «${agent.hostname}»`, `Confirma escribiendo «${agent.hostname}»`)}
          hint={t("Type the exact hostname to enable the button.", "Escribe el nombre de host exacto para habilitar el botón.")}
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
            {t("Cancel", "Cancelar")}
          </Button>
          <Button variant="danger" onClick={remove} loading={busy} disabled={!confirmed}>
            {t("Delete agent", "Eliminar equipo")}
          </Button>
        </div>
      </div>
    </Modal>
  );
}
