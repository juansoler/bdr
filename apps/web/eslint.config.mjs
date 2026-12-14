// ESLint (flat config) para el panel. `next/core-web-vitals` trae las
// reglas de React Hooks (rules-of-hooks en error) y accesibilidad básica;
// el resto de avisos no bloquean (ver CI: sin --max-warnings).
import { FlatCompat } from "@eslint/eslintrc";
import path from "node:path";
import { fileURLToPath } from "node:url";

const dir = path.dirname(fileURLToPath(import.meta.url));
const compat = new FlatCompat({ baseDirectory: dir });

const ignoresConfig = {
  // Artefactos de build y configs de tooling (sin reglas que aplicar).
  ignores: [".next/**", "out/**", "node_modules/**"],
};

const nextRules = compat.extends("next/core-web-vitals", "next");

const eslintConfig = [ignoresConfig, ...nextRules];

export default eslintConfig;
