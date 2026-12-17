#!/bin/sh
# Checks del CI sobre el artefacto _site (id=main, sin residuos __BDR_, en/ presente).
#
# El artefacto lo componen la landing (site/ → _site/) y el portal de
# documentación (apps/docs/dist → _site/docs/), ensamblados en el job `site`
# de CI con el mismo base que usa Pages.
set -e
test -f _site/index.html
grep -q 'id="main"' _site/index.html
grep -q 'id="main"' _site/en/index.html
if grep -R -q '__BDR_' _site; then
  echo 'FALLO: residuo __BDR_'
  exit 1
fi
grep -q 'hreflang="en"' _site/index.html
grep -q 'hreflang="es"' _site/en/index.html
grep -q 'softwareVersion' _site/en/index.html

# Enlaces de la landing al portal de documentación.
grep -q 'href="docs/"' _site/index.html
grep -q 'href="../docs/"' _site/en/index.html

# Portal de documentación (Astro Starlight) bajo _site/docs/.
test -f _site/.nojekyll
test -f _site/docs/index.html
test -f _site/docs/es/index.html
test -d _site/docs/_astro
test -d _site/docs/pagefind

echo "site OK: landing + docs (en/es), sin residuos, hreflang y softwareVersion presentes"
