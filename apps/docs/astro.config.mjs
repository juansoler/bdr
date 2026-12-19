// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

// El sitio y la subruta se parametrizan por entorno para que el mismo proyecto
// funcione bajo GitHub Pages (juansoler.github.io/bdr/docs) o en un dominio
// propio (p. ej. bdr.example.com/docs) sin tocar código. El workflow de Pages
// inyecta DOCS_SITE/DOCS_BASE; estos valores son los defaults de ese canal.
const site = process.env.DOCS_SITE || 'https://juansoler.github.io';
const base = process.env.DOCS_BASE || '/bdr/docs';

export default defineConfig({
	site,
	base,
	trailingSlash: 'always',
	integrations: [
		starlight({
			title: 'BDR Docs',
			description:
				'Documentación de BDR Self-Hosted: plataforma self-hosted de backup y recuperación ante desastres.',
			defaultLocale: 'root',
			locales: {
				// Inglés en la raíz (/bdr/docs/) y español bajo /bdr/docs/es/.
				root: { label: 'English', lang: 'en' },
				es: { label: 'Español', lang: 'es' },
			},
			social: [
				{ icon: 'github', label: 'GitHub', href: 'https://github.com/juansoler/bdr' },
			],
			editLink: {
				baseUrl: 'https://github.com/juansoler/bdr/edit/main/apps/docs/src/content/docs/',
			},
			components: {
				// Cabecera con enlace de retorno a la landing del proyecto.
				SiteTitle: './src/components/SiteTitle.astro',
			},
			customCss: ['./src/styles/custom.css'],
			// Falla el build si algún enlace interno de la documentación se rompe,
			// también con el base real. Es el check principal de CI para docs.
			// Es un plugin de Starlight (va en `plugins`), no una integración.
			plugins: [starlightLinksValidator()],
			sidebar: [
				{
					label: 'Getting Started',
					translations: { es: 'Primeros pasos' },
					items: [
						{ slug: 'quick-start/docker' },
						{ slug: 'quick-start/binary-install' },
						{ slug: 'quick-start/first-backup' },
						{ slug: 'quick-start/package-managers' },
					],
				},
				{
					label: 'Deployment & Security',
					translations: { es: 'Despliegue y seguridad' },
					items: [{ autogenerate: { directory: 'deployment' } }],
				},
				{
					label: 'Workloads',
					translations: { es: 'Cargas de trabajo' },
					items: [{ autogenerate: { directory: 'workloads' } }],
				},
				{
					label: 'Storage & Recovery',
					translations: { es: 'Almacenamiento y recuperación' },
					items: [{ autogenerate: { directory: 'recovery' } }],
				},
				{
					label: 'Reference',
					translations: { es: 'Referencia' },
					items: [{ autogenerate: { directory: 'reference' } }],
				},
			],
		}),
	],
});
