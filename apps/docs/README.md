# BDR Docs

Portal de documentación de BDR Self-Hosted, construido con Astro Starlight y
publicado bajo `https://juansoler.github.io/bdr/docs/`.

- Inglés (por defecto): `/bdr/docs/`
- Español: `/bdr/docs/es/`

## Comandos

```sh
npm ci
npm run build     # compila a dist/ y valida todos los enlaces internos
npm run dev       # servidor de desarrollo
npm run preview   # previsualiza el build
```

## Estructura

- `src/content/docs/` — páginas en inglés.
- `src/content/docs/es/` — páginas en español.
- `src/components/SiteTitle.astro` — cabecera con enlace de retorno a la landing.
- `src/styles/custom.css` — tema (paleta navy/lima y tipografías de la landing).
- `astro.config.mjs` — sitio, `base`, locales, sidebar y plugin
  `starlight-links-validator`.

Las convenciones de contenido y enlaces están en `AGENTS.md`.
