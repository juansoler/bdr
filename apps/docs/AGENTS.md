## Development

When starting the dev server, use background mode:

```
astro dev --background
```

Manage the background server with `astro dev stop`, `astro dev status`, and `astro dev logs`.

## Documentation

Full documentation: https://docs.astro.build

Consult these guides before working on related tasks:

- [Adding pages, dynamic routes, or middleware](https://docs.astro.build/en/guides/routing/)
- [Working with Astro components](https://docs.astro.build/en/basics/astro-components/)
- [Using React, Vue, Svelte, or other framework components](https://docs.astro.build/en/guides/framework-components/)
- [Adding or managing content](https://docs.astro.build/en/guides/content-collections/)
- [Adding styles or using Tailwind](https://docs.astro.build/en/guides/styling/)
- [Supporting multiple languages](https://docs.astro.build/en/guides/internationalization/)

## Convenciones del proyecto (BDR)

- El build valida todos los enlaces internos con `starlight-links-validator`:
  tras editar contenido, `npm run build` debe pasar en verde.
- Enlaces internos en el cuerpo y en las acciones del hero: SIEMPRE rutas
  absolutas con el `base` incluido (`/bdr/docs/quick-start/docker/`, y bajo
  `es/`: `/bdr/docs/es/quick-start/docker/`) y barra final. No uses enlaces
  relativos (`./`, `../`): con `trailingSlash: 'always'` no resuelven en el
  navegador y `starlight-links-validator` los rechaza. Si alguna vez cambia
  `DOCS_BASE`, hay que reescribir el prefijo `/bdr/docs/` del contenido.
- El contenido no enlaza a la landing del proyecto: el back-link a `/bdr/` ya
  está en `src/components/SiteTitle.astro`.
- Las fuentes OFL viven en `src/assets/fonts/` y se referencian desde
  `src/styles/custom.css` con URL relativa (Vite las empaqueta con el `base`).
- Fuentes de verdad del contenido: `docs/` (ingeniería), `README.md`/`README.es.md`,
  `deploy/` (`.env.example`, `PRODUCTION.md`). No inventes flags ni rutas: si
  no está en las fuentes, no va en las docs.
