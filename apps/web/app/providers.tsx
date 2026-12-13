"use client";

import { useEffect, useState } from "react";
import { Login } from "@/components/Login";
import { Shell } from "@/components/Shell";
import { AuthContext, CSRF_STORAGE_KEY } from "@/lib/auth";
import { API_BASE } from "@/lib/api";
import { LanguageProvider, useT } from "@/lib/language-context";

const STORAGE_KEY = "bdr_admin_token";

function ProvidersInner({ children }: { children: React.ReactNode }) {
  const t = useT();
  const [token, setToken] = useState<string | null>(null);
  const [authMethod, setAuthMethod] = useState<"token" | "cookie">("token");
  const [ready, setReady] = useState(false);

  useEffect(() => {
    const stored = window.sessionStorage.getItem(STORAGE_KEY);
    if (stored) {
      setToken(stored);
      setAuthMethod("token");
      setReady(true);
      return;
    }
    // Sin token pegado: ¿hay una sesión de cookie válida (/auth/login)?
    // El CSRF de la sesión llega en la respuesta y se conserva en
    // sessionStorage para las mutaciones. 401 → pantalla de login.
    (async () => {
      try {
        const res = await fetch(`${API_BASE}/api/v1/auth/me`, {
          credentials: "include",
          cache: "no-store",
        });
        if (res.ok) {
          const me = (await res.json()) as { session?: { mfa_passed?: boolean }; csrf_token?: string };
          if (me.session?.mfa_passed) {
            window.sessionStorage.setItem(CSRF_STORAGE_KEY, me.csrf_token ?? "");
            setAuthMethod("cookie");
            setToken("");
            setReady(true);
            return;
          }
        }
      } catch {
        // sin conexión: pantalla de login
      }
      setReady(true);
    })();
  }, []);

  if (!ready) {
    return (
      <div className="relative z-10 flex min-h-screen items-center justify-center">
        <div className="text-center">
          <div className="mx-auto h-8 w-8 animate-spin border border-signal border-t-transparent" />
          <p className="mt-4 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
            {t("Starting console", "Iniciando consola")}
          </p>
        </div>
      </div>
    );
  }

  if (token === null) {
    return (
      <Login
        onSignIn={(value) => {
          window.sessionStorage.setItem(STORAGE_KEY, value);
          window.sessionStorage.removeItem(CSRF_STORAGE_KEY);
          setToken(value);
          setAuthMethod("token");
        }}
        onCookieSignIn={(csrf) => {
          window.sessionStorage.setItem(CSRF_STORAGE_KEY, csrf);
          setToken("");
          setAuthMethod("cookie");
        }}
      />
    );
  }

  const signOut = async () => {
    if (authMethod === "cookie") {
      // Revoca la sesión en el servidor, no solo en el navegador.
      try {
        const csrf = window.sessionStorage.getItem(CSRF_STORAGE_KEY) ?? "";
        await fetch(`${API_BASE}/api/v1/auth/logout`, {
          method: "POST",
          credentials: "include",
          headers: { "X-CSRF-Token": csrf },
        });
      } catch {
        // la sesión local se limpia igualmente
      }
      window.sessionStorage.removeItem(CSRF_STORAGE_KEY);
    } else {
      window.sessionStorage.removeItem(STORAGE_KEY);
    }
    setToken(null);
  };

  return (
    <AuthContext.Provider value={{ token, authMethod, signOut }}>
      <Shell>{children}</Shell>
    </AuthContext.Provider>
  );
}

export function Providers({ children }: { children: React.ReactNode }) {
  return (
    <LanguageProvider>
      <ProvidersInner>{children}</ProvidersInner>
    </LanguageProvider>
  );
}
