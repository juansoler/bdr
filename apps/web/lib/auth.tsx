"use client";

import { createContext, useContext } from "react";

export interface AuthContextValue {
  /** Bearer de administración (vacío en sesión de cookie). */
  token: string;
  /** Método activo: token pegado o sesión de cookie (/auth/login). */
  authMethod: "token" | "cookie";
  signOut: () => void;
}

export const AuthContext = createContext<AuthContextValue | null>(null);

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext);
  if (!value) {
    throw new Error("useAuth debe usarse dentro de Providers");
  }
  return value;
}

// CSRF de la sesión de cookie (el token de sesión vive en una cookie
// HttpOnly que JS no puede leer; el CSRF sí viaja al panel por /auth/me y
// debe enviarse en cada mutación). No es secreto: su función es probar que
// la petición sale de este origen.
export const CSRF_STORAGE_KEY = "bdr_csrf";

export function csrfHeader(): Record<string, string> {
  if (typeof window === "undefined") return {};
  const csrf = window.sessionStorage.getItem(CSRF_STORAGE_KEY);
  return csrf ? { "X-CSRF-Token": csrf } : {};
}
