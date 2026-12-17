---
title: "Verificación de recuperabilidad"
description: "Por qué una copia no verificada no es una copia: SHA-256 de puntos de restauración, comprobaciones programadas, ISO de rescate y cadena de auditoría."
sidebar:
  order: 4
---

Un backup no está terminado porque el job salga con cero. Está terminado cuando
has **demostrado que se puede restaurar**. La verificación es parte del
producto, no una tarea opcional: cada punto de restauración tiene un estado de
verificación, cada motor de base de datos ejecuta su propia comprobación de
consistencia y la ISO de rescate relee lo que escribe.

El mismo principio marca el ritmo operativo: un repositorio lleno de snapshots
que nadie restauró nunca es una hipótesis, no un plan de recuperación.

## Qué se verifica hoy

| Área | Qué se comprueba | Dónde lo ves |
|---|---|---|
| Puntos de ficheros | Estructura y contenido de los snapshots de Kopia: segmentos, metadatos y, con verificación de contenido, descarga + descifrado + descompresión | **Restore points → Verify** |
| Puntos de imagen, VM y LXC | SHA-256 de cada segmento reescrito; SHA-256 lineal del disco completo al restaurar | Resultado y evidencia de la restauración |
| Restauración de VM a VM nueva | `verify_after_restore` opcional recalcula el SHA-256 por disco | Resumen de restauración de VMware |
| SQL Server | `VERIFYONLY` tras el backup, `DBCC CHECKDB` y `verify_cron` programado en los planes | Página de SQL Server y estado del plan |
| PostgreSQL | `pg_restore --list` sobre cada volcado en formato custom | Página de PostgreSQL |
| Restauración con la ISO de rescate | Relee el disco físico y comprueba el SHA-256 de cada segmento y del disco completo | Resumen final en pantalla |
| Auditoría | Cadena de hashes sobre los eventos de auditoría | **Audit → Verify** o `GET /admin/audit/verify` |

### Verificación de snapshots de Kopia

Kopia ofrece dos profundidades y el panel expone ambas:

- **Estructural** (`kopia snapshot verify`): valida índices, blobs y metadatos
  contra el repositorio. Es barata y responde "¿están todas las piezas?" sin
  descargar datos.
- **Contenido** (`--verify-files-percent=100` con `--file-parallelism=10`):
  descarga, descifra y descomprime los ficheros, lo que equivale casi a una
  restauración de prueba. Para repositorios grandes, ejecuta una muestra
  (alrededor del 1 %) de forma rutinaria y una pasada completa del 100 % en una
  ventana amplia de mantenimiento.
- Para un fichero al azar, la comprobación rápida más fuerte es restaurarlo y
  comparar su hash con el original guardado al lado.

La verificación estructural por sí sola no detecta el bit rot posterior a la
subida; solo leer el contenido de vuelta lo hace. Para el modelo que hay detrás,
véase [Motores de almacenamiento](/bdr/docs/es/recovery/storage-engines/).

### SQL Server y PostgreSQL

Ambos motores de base de datos verifican sus propios backups:

- **SQL Server** ejecuta `VERIFYONLY` al completar el backup, los planes llevan
  un `verify_cron` que recompone la comprobación con una programación y
  `DBCC CHECKDB` está disponible desde el panel con alerta ante corrupción. La
  custodia del certificado de cifrado nativo también avisa si falta el
  certificado.
- **PostgreSQL** valida cada volcado en formato custom con `pg_restore --list`
  justo después de escribirlo, así que un volcado truncado se detecta al hacer
  el backup y no al restaurar.

Véase [SQL Server](/bdr/docs/es/workloads/sql-server/) y
[PostgreSQL](/bdr/docs/es/workloads/postgresql/) para los pasos en el panel.

### Verificación física en la ISO de rescate

La restauración bare-metal es la única vía en la que la verificación ocurre
sobre el hardware real. Tras escribir cada segmento de 64 MiB en su offset, el
asistente descarta la caché de páginas del kernel, relee los sectores escritos
del disco físico y comprueba el **SHA-256 del segmento** y el **`Disk.SHA256`
lineal** del disco completo. Si un sector no coincide, el resumen lo indica.

En discos muy grandes la relectura lleva tiempo; pulsar **ESC** durante la
restauración omite la verificación física, y las ejecuciones desatendidas usan
`--no-verify`. El resumen final indica que se omitió la verificación, así que la
evidencia sigue siendo honesta. Está documentado en
[Bare metal e ISO de rescate](/bdr/docs/es/workloads/bare-metal/).

### La cadena de auditoría

Las acciones relevantes para la seguridad —restauraciones, borrados, rotaciones
de credenciales, revocaciones, inicios de sesión fallidos— se añaden a un registro
de auditoría encadenado por hash: cada evento incluye el hash del anterior, de
modo que quitar o editar un evento rompe la cadena.

- En el panel: **Audit → Verify**.
- Por la API: `GET /admin/audit/verify`.
- Con almacenamiento PostgreSQL, los eventos viven en la tabla `audit_events` y
  la comprobación lee de ella; viajan dentro del volcado de la base de datos.

Un resultado en verde significa que el registro no se ha manipulado desde la
última comprobación. Un resultado en rojo es un incidente de seguridad, no un
fallo de la base de datos: conserva el registro y sigue el runbook de
incidencias de [Despliegue y seguridad](/bdr/docs/es/deployment/security/).

## La escalera de verificación (incluido el roadmap)

El modelo objetivo completo define cinco niveles. Solo los primeros están
disponibles como automatización; el resto es **roadmap** y no debe planificarse
como disponible:

| Nivel | Qué hace | Cadencia | Estado |
|---|---|---|---|
| 1 — Estructural | Kopia `snapshot verify`: índices, blobs, metadatos | Diaria en mantenimiento | Disponible; se lanza desde el panel |
| 2 — Contenido | Descarga + descifra + descomprime una muestra o el 100 % | Semanal / mensual | Disponible; se lanza desde el panel |
| 3 — Imagen | Reconstruye la imagen y compara layout, tamaño y hashes | Mensual | Roadmap (Fase 2–3): las comprobaciones de hash al restaurar existen, la reconstrucción programada no |
| 4 — Arranque | Crea una VM temporal en red aislada y la arranca | Mensual | Roadmap (Fase 3) |
| 5 — DR completo | Pierde el plano de control y restaura desde S3 con la ISO | Trimestral | Roadmap (Fase 3) — la vía de la ISO existe, el ejercicio automatizado no |

:::tip[Restaurar es la única prueba que cuenta]
Los niveles 1 y 2 detectan pronto piezas ausentes y corruptas. No demuestran que
la máquina arranque ni que la base de datos levante. Hasta que lleguen los
niveles 4–5, programa simulacros manuales: arranca una VM de prueba desde un
punto y restaura un volcado en una instancia de laboratorio.
:::

## Ritmo operativo recomendado

| Frecuencia | Comprobación |
|---|---|
| Diaria | Jobs fallidos, alertas, capacidad del repositorio, retraso de la réplica |
| Semanal | Restaurar un fichero al azar de un plan al azar; revisar resultados de verificación de contenido |
| Mensual | Restauración de imagen/VM a un destino temporal; revisión de `DBCC CHECKDB` y `verify_cron`; revisión de accesos |
| Trimestral | Ejercicio de DR completo (restaurar el plano de control y un servicio desde el destino); rotación de secretos |
| Anual | Simulacro de la ceremonia de clave y revisión de arquitectura |

Elige la frecuencia por criticidad, no de forma uniforme: un plan crítico puede
exigir una prueba de arranque mensual mientras que uno estándar se conforma con
el nivel 2. Registra la elección por plan para que el hueco sea visible en lugar
de accidental.

## Leer resultados y evidencia

Toda verificación debe dejar algo más que un color:

| Elemento | Por qué importa |
|---|---|
| Caso, fecha y punto verificado | Demuestra qué copia se probó |
| Comandos o acción en el panel | Hace el resultado reproducible |
| Resultado (`pass` / `fail`) y duración | Demuestra que la prueba se ejecutó de verdad |
| Evidencia (consola, captura, hash, extracto de log) | Lo que acepta un auditor |
| Fallo y seguimiento | Convierte un resultado rojo en una acción |

Guarda la evidencia en el ticket o en el registro de operaciones, no solo en el
panel: el punto de restauración puede salir de la retención mientras la evidencia
sigue siendo necesaria.

## Lo que la verificación no demuestra

- Una comprobación estructural no demuestra que la aplicación arranque: solo lo
  hace un arranque o una restauración en una base de laboratorio.
- Un backup correcto no demuestra que el **destino** sea restaurable: verifica
  desde el lugar del que realmente restaurarías, incluido S3.
- Una verificación hecha antes de un cambio de retención o de la expiración de un
  bloqueo no cubre la copia que caduca después.
- Una cadena de hashes en verde demuestra que el registro está intacto; no
  demuestra que los eventos que recoge estuvieran autorizados.

Para actuar ante un resultado fallido, ve a
[Procedimientos de restauración](/bdr/docs/es/recovery/restore/). Para ajustar cuánto sobreviven las
copias verificadas, véase [Programación y retención GFS](/bdr/docs/es/recovery/retention/).
