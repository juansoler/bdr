---
title: Modelo de seguridad
description: Cómo protege BDR los agentes, el panel y tus copias — mTLS, TOTP, tokens de API, secretos AES-256-GCM, custodia de claves y auditoría encadenada.
sidebar:
  order: 2
---

BDR da por hecho que las máquinas protegidas, el plano de control y el almacenamiento de las copias pueden ser atacados por separado, así que no depende de un único muro. Los agentes tienen que presentar un certificado de cliente para hablar con el plano de control; las personas entran con sesión y TOTP; los secretos se cifran en reposo con una clave que nunca vive en la base de datos; las copias se cifran en el agente antes de salir de la máquina; y cada acción administrativa queda en una cadena de auditoría verificable por hash.

Esta página explica las propiedades de ese modelo y dónde no conviene escatimar cuando operas el stack. La puesta en marcha paso a paso está en [Despliegue en producción](/bdr/docs/es/deployment/production/), la geometría de bare-metal y break-glass en [Bare metal y ISO de rescate](/bdr/docs/es/workloads/bare-metal/), y cómo se verifican las restauraciones en [Verificación](/bdr/docs/es/recovery/verification/).

## Defensa en profundidad de un vistazo

| Capa | Qué la protege | Dónde te la encuentras |
|---|---|---|
| Agente ↔ plano de control | mTLS obligatorio en un listener propio, certificados emitidos y CA fijada | Puerto 8443, generado por el instalador y el token de enrolamiento |
| Panel y API | Sesión + TOTP para personas, roles RBAC, TLS delante | Caddy en 443; `BDR_ADMIN_TOKEN` solo para automatización |
| Credenciales de máquina | Tokens de API `bdt_`, guardados con hash y revocables | Panel **System → API & CLI** o autoservicio |
| Secretos en reposo | AES-256-GCM con `BDR_SECRET_KEY` como clave de cifrado de claves | `.env`, nunca se devuelven en claro |
| Datos de las copias | Cifrado en cliente, dedup y zstd dentro del agente (Kopia) | Repositorio o KRS; el almacenamiento solo ve texto cifrado |
| Rastro de auditoría | Cadena de hashes append-only verificable a demanda | Panel **System → SHA-256 audit** |
| Recuperación ante desastres | ISO de rescate y clave del repositorio custodiada offline | Sin necesidad del plano de control |

## Agentes: mTLS obligatorio, no opcional

El control arranca con un segundo listener, en `--agent-addr 0.0.0.0:8443`, que exige y verifica el certificado de cliente. Está deliberadamente separado del listener del panel/API: una sesión de navegador nunca puede hacer pasar por un agente, y al puerto de agentes no se llega con la sesión del panel. En el stack de producción Compose publica para el control solo ese puerto, con `--agent-url https://<BDR_PUBLIC_HOST>:8443` y `--agent-tls-names` construidos a partir de `BDR_PUBLIC_HOST`.

El alta se hace con un token de un solo uso generado en el panel o por la API. Una vez enrolado, el agente tiene un certificado de cliente emitido en el enrolamiento, lo renueva automáticamente y ese certificado queda ligado a su API key. El agente además fija la identidad del servidor: la huella registrada en el alta se vuelve a comprobar y, si cambia, se rechaza en lugar de confiar en silencio en un endpoint nuevo. Revocar un agente invalida su acceso en la API y en Kopia, de modo que un agente revocado no puede seguir copiando ni leyendo el repositorio.

Hay una propiedad de diseño que conviene conocer: el agente nunca se queda escuchando para el plano de control. Es él quien abre la conexión hacia fuera para heartbeats, trabajos, descargas e incluso sesiones de consola o pantalla remota, así que una máquina protegida no necesita ninguna regla entrante en el firewall.

## Acceso al panel: RBAC, sesiones y TOTP

Las personas usan el panel con una sesión y TOTP; el token maestro no es el login interactivo. Los roles se aplican en cada petición (admin, operator, viewer) y las acciones de usuario se registran con actor, objeto y contexto de la petición. Las contraseñas se almacenan con hash y la verificación TOTP es del lado servidor; los secretos TOTP están entre los secretos cifrados y nunca se guardan en claro.

`BDR_ADMIN_TOKEN` es el token de arranque y de servicio, el «token del panel». Mantenlo fuera de navegadores y de scripts que no lo necesiten, trátalo como una credencial de automatización de emergencia y usa las sesiones de usuario con TOTP para la administración diaria. El stack de producción lo exige para arrancar, así que guárdalo en tu gestor de secretos junto al resto de valores.

## Tokens de API y revocación en cascada

La automatización y la CLI (`bdrctl`) no necesitan el token maestro. El panel emite tokens de API con permisos RBAC en **System → API & CLI**, y cada usuario puede crear tokens personales para sí mismo. Los tokens llevan el prefijo `bdt_`, se guardan como hash conservando solo un prefijo corto para mostrarlos, pueden llevar caducidad y se revocan en cualquier momento; la auditoría registra por separado la creación y la revocación.

La revocación va en cascada: deshabilitar o borrar un usuario revoca también sus tokens personales, no solo su sesión. Eso importa cuando se va un empleado o se pierde un portátil: hay un único sitio donde cortar el acceso y cubre tanto el uso interactivo como el programático.

## Secretos en reposo: AES-256-GCM con envelope encryption

BDR cifra los secretos almacenados con AES-256-GCM. `BDR_SECRET_KEY` es la clave de cifrado de claves (KEK): envuelve las claves de datos que sellan cada secreto (semillas TOTP, credenciales de webhooks y SMTP, credenciales de repositorio y contraseñas de Kopia por agente). El secreto en claro nunca llega a PostgreSQL, a las exportaciones de estado, a las respuestas de la API ni a los logs: la API devuelve identificadores, no valores. Cada secreto va ligado a su nombre e identificador como datos asociados, de modo que un texto cifrado no se puede mover a otro registro sin fallar la autenticación.

De ahí salen dos consecuencias:

- **Si pierdes `BDR_SECRET_KEY`, los secretos se han perdido.** No hay puerta trasera ni camino de recuperación; los valores cifrados se quedan en la base como bloques opacos. Copia la clave a tu gestor de secretos corporativo y guarda una copia offline fuera del servidor.
- **No la regeneres nunca en un stack ya inicializado.** Cambiar `BDR_SECRET_KEY` (o restaurar otra distinta) deja ilegibles todos los secretos sellados con la clave anterior. En el despliegue de laboratorio sin la variable, el proceso genera `/data/secret.key`; en producción, define la variable de forma explícita y respáldala como cualquier otra credencial.

La misma regla vale para `BDR_KOPIA_PASSWORD`: es la clave del repositorio Kopia. Sin ella, las copias son datos cifrados que nadie puede abrir.

## Custodia de la clave maestra

El punto más peligroso no es la base de datos ni el servidor: es perder la clave conservando los datos. Por eso la clave del repositorio y `BDR_SECRET_KEY` tienen que vivir en una cadena de custodia que no dependa del plano de control:

- Guarda una copia en el gestor de secretos corporativo (o bóveda equivalente), restringida a los propietarios de la plataforma.
- Guarda una copia offline en caja fuerte, en un soporte que no esté conectado al servidor.
- Reparte las claves con un esquema de compartición de secretos (la ceremonia Shamir 3-de-5 es la recomendada) y entrega cada parte a un custodio distinto: nadie debe reunir por sí solo partes suficientes para reconstruir la clave, y ninguna parte se guarda en PostgreSQL, en el repositorio, en Git, en correo ni en la nube.
- Registra quién tiene cada parte, cuándo se verificó y cuándo se rotó; vuelve a repartir y destruye las partes antiguas tras cualquier break-glass, sospecha de compromiso o cambio de custodios.
- Haz un simulacro periódico de recuperación con tres partes y sin plano de control. Un procedimiento de custodia que no se ha probado no es un procedimiento.

:::caution[No guardes la llave junto a la cerradura]
Un `.env` con `BDR_SECRET_KEY` y `BDR_KOPIA_PASSWORD` en el mismo volumen que `bdr-control-data` es cómodo, no seguro. El valor de la copia offline está justamente en que sobrevive a la pérdida o al compromiso del servidor. Trata las partes como activos físicos y revísalas al menos una vez al año.
:::

## Las copias en sí: cifradas en el agente

Las copias de ficheros son snapshots reales de Kopia: incrementales, con deduplicación por contenido, compresión zstd y cifrado que se hace **en el agente** antes de que salga un solo byte de la máquina. El plano de control y el repositorio solo guardan texto cifrado. Eso significa que un operador del almacenamiento, un NAS comprometido o un bucket S3 filtrado no rinden contenido de ficheros: solo bloques opacos sin la clave del repositorio.

El límite es el endpoint: el cifrado en cliente protege el almacenamiento y el transporte, no una máquina ya comprometida mientras su agente tiene la clave en memoria. Proteger los agentes y sus credenciales (mTLS, revocación, exposición mínima en el firewall) forma parte del mismo modelo.

Con el Kopia Repository Server opcional, cada agente recibe además credenciales propias: las ACL por usuario del servidor aíslan a los agentes entre sí y el control aprovisiona, rota y borra esos usuarios a medida que los agentes se enrolan, rotan o revocan. Queda un matiz inherente a Kopia: el servidor no liga el hostname en el handshake, así que quien robe el usuario y la contraseña de un agente puede acceder a los datos de ese agente desde cualquier máquina; la respuesta es rotar esas credenciales o revocar el agente. El KRS refresca su catálogo de usuarios cada 15 segundos, por lo que un trabajo lanzado justo después de una rotación puede fallar una vez y recuperarse en el reintento.

## Registro de auditoría encadenado por hash

Los eventos administrativos y relevantes para la seguridad se añaden a `audit_events` en PostgreSQL encadenados por hash: cada entrada cubre a la anterior, así que alterar o borrar un registro rompe todos los eslabones posteriores. La verificación es a demanda: **System → SHA-256 audit → Verify SHA-256** en el panel, o `GET /api/v1/admin/audit/verify`. El resultado es **Chain intact** o **Chain broken**, con el número de eventos, el rango de secuencia y, si está roto, la secuencia donde se detectó.

La cadena vive con la base de datos, así que las copias de la base llevan también la auditoría, y la comprobación de `/api/v1/admin/audit/verify` es uno de los chequeos rutinarios tras una restauración. Las situaciones sospechosas, como trabajos fallidos en masa o agentes offline, aparecen como alertas del panel (y pueden enviarse a webhook o email con reintentos, configurados en **System → Alerts and channels**).

## Superficie de red: qué exponer y a quién

| Puerto | Servicio | Quién puede alcanzarlo |
|---|---|---|
| 80, 443 | Caddy → panel, API REST, descargas de agentes | Red de gestión y navegadores (TLS; `tls internal` salvo que pongas ACME o un proxy corporativo) |
| 8443 | Listener mTLS de agentes del control | Solo agentes |
| 51515 | Kopia Repository Server (perfil `server`) | Solo agentes, y solo si el KRS está activado |
| 5432 (interno) | PostgreSQL | Sin publicar en el host; solo la red interna de Compose |
| 8080 (interno) | API del control dentro del contenedor | Se llega a través de Caddy; nunca se publica directamente |

El Compose de producción publica 80/443 para Caddy, 8443 para el control y 51515 para el KRS si arrancas ese perfil; PostgreSQL y el puerto interno de la API del control se quedan en la red de Compose. No publiques 8443 ni 51515 a internet. Si necesitas administración remota, mete el plano de control en una VPN o malla (por ejemplo NetBird, como describe el runbook) y cambia `BDR_PUBLIC_HOST` y las URL a la dirección de la malla en vez de abrir puertos. Terminar el TLS en un proxy que no propaga la identidad del cliente es un error con el listener 8443: la comprobación del certificado tiene que llegar hasta el propio control.

## Break-glass: restaurar con la ISO de rescate y sin plano de control

Si el plano de control se pierde o deja de ser confiable, no lo necesitas para recuperar: la ISO de rescate oficial arranca un host limpio, conecta con el repositorio del NAS o S3 y restaura el snapshot usando la clave del repositorio reconstruida desde la custodia. El flujo es el de cualquier recuperación ante desastres: declarar el incidente, reunir al menos tres de las cinco partes (como mínimo dos personas), arrancar la ISO en un host limpio aislado del plano de control, reconstruir la clave en memoria, verificar la integridad contra el repositorio, restaurar el snapshot necesario, reparar el arranque y verificar, destruir después la clave en memoria y los temporales, rotar la clave y volver a repartir las partes, y registrarlo todo en el libro de custodia.

El break-glass nunca es una operación rutinaria y la clave nunca se escribe en un fichero persistente. Ningún operador debería a la vez aprobar y ejecutar una restauración break-glass, y el rastro de auditoría junto al libro físico de custodia son la única evidencia de que se siguió el procedimiento: anota de inmediato la hora, los participantes, las partes usadas, el resultado y la rotación posterior. La ISO y sus capacidades de reparación de arranque están en [Bare metal y ISO de rescate](/bdr/docs/es/workloads/bare-metal/); las comprobaciones que hacer tras cualquier restauración están en [Verificación](/bdr/docs/es/recovery/verification/).

## Escenarios de amenaza y sus límites

| Escenario | Impacto | Qué lo limita |
|---|---|---|
| Cuenta del panel comprometida | Alto | TOTP, RBAC, auditoría encadenada, `BDR_ADMIN_TOKEN` separado de los logins humanos |
| Agente comprometido | Medio | Certificado de cliente ligado a su API key, usuario y ACL propios en el KRS, revocación, sin puertos entrantes |
| Credenciales KRS de un agente robadas | Medio | Las ACL restringen el acceso a los snapshots de ese agente; rota las credenciales o revoca el agente |
| Almacenamiento NAS o S3 comprometido | Alto | El cifrado en cliente mantiene el contenido ilegible; Object Lock en S3 protege los objetos frente al borrado (GOVERNANCE es reversible por un principal privilegiado, COMPLIANCE no) |
| `BDR_SECRET_KEY` comprometida | Crítico | Sustituir la clave, volver a sellar los secretos y rotar todas las credenciales que protegía |
| Clave del repositorio o partes perdidas | Crítico | Las partes offline la reconstruyen 3-de-5; si quedan menos de tres, las copias siguen ilegibles: no hay puerta trasera |

:::tip[El almacenamiento no es un ancla de confianza]
La frontera del cifrado es el agente. Un proveedor, un administrador del NAS o un bucket filtrado ven texto cifrado, y el plano de control nunca necesita tu clave de copias guardada junto a los datos.
:::

## Lista de endurecimiento

- `.env` con permisos 600, fuera de Git, y sus valores en el gestor de secretos corporativo.
- `BDR_SECRET_KEY` y `BDR_KOPIA_PASSWORD` tienen copias offline en al menos tres custodios separados.
- Primer usuario del panel creado y TOTP activado; `BDR_ADMIN_TOKEN` restringido a la automatización que de verdad lo necesita.
- Solo se publican 80/443, 8443 y, si se usa, 51515, y el firewall los limita a la red de gestión y a los agentes.
- El TLS delante del panel es válido, o termina en un proxy corporativo; el listener de agentes no está detrás de un proxy que borre la identidad del cliente.
- Los tokens de API (`bdt_`) tienen el rol que les toca, caducidad cuando sea posible y se revocan cuando ya no se usan.
- La cadena de auditoría verifica en verde antes y después de cada actualización o restauración, y se ha probado una restauración de volcado de la base.
- Se ha hecho una copia y restauración de ficheros extremo a extremo en cada SO crítico, y un simulacro break-glass ha reconstruido la clave desde las partes sin el servidor.
