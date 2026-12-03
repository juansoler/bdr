"use client";

import { createContext, useCallback, useContext, useEffect, useState } from "react";
import { getLanguage, setLanguage, type Language } from "@/lib/language";

interface LanguageCtx {
  lang: Language;
  setLang: (lang: string) => void;
}

const LanguageContext = createContext<LanguageCtx | null>(null);

export function LanguageProvider({ children }: { children: React.ReactNode }) {
  // Start with English on both the server and the first client render so the
  // hydration output matches. The persisted preference is applied right after
  // mount, in an effect.
  const [lang, setLangState] = useState<Language>("en");

  useEffect(() => {
    const stored = getLanguage();
    setLangState(stored);
  }, []);

  useEffect(() => {
    document.documentElement.lang = lang;
  }, [lang]);

  const setLang = useCallback((next: string) => {
    const value: Language = next === "es" ? "es" : "en";
    setLanguage(value);
    setLangState(value);
  }, []);

  return (
    <LanguageContext.Provider value={{ lang, setLang }}>
      {children}
    </LanguageContext.Provider>
  );
}

export function useLanguage(): LanguageCtx {
  const ctx = useContext(LanguageContext);
  if (!ctx) throw new Error("useLanguage must be used within LanguageProvider");
  return ctx;
}
