#!/bin/sh
# Checks del CI sobre el artefacto _site (id=main, sin residuos __BDR_, en/ presente).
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
echo "site OK: id=main, sin residuos, hreflang y softwareVersion presentes"
