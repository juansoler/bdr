---
title: "Programación y retención GFS"
description: "Cómo decide BDR cuándo se ejecuta una copia y cuánto vive: planes cron, ventanas de programación, herencia de grupos, retención GFS y su efecto con la dedup."
sidebar:
  order: 2
---

Una política de backup tiene dos mitades. La programación responde **cuándo**
se ejecuta la copia; la retención responde **cuánto tiempo** sigue siendo
recuperable. Ambas viven en el mismo plan, y por eso ajustar una sin mirar la
otra es la causa habitual de un repositorio que crece demasiado rápido o de un
histórico demasiado corto cuando por fin hace falta.

Esta página cubre los planes cron, las ventanas de programación, la herencia de
grupos y la retención GFS, y explica por qué borrar un punto de restauración no
libera espacio de inmediato en un repositorio deduplicado.

## Planes, ventanas y grupos

Un plan asocia una carga (ficheros, imagen completa, VM, base de datos), un
destino, una expresión cron con su zona horaria, una ventana de programación
opcional y una política de retención. Se asigna a un equipo o a un **grupo**, y
cada ejecución crea un punto de restauración en el catálogo.

### Cron y ventanas

- La expresión cron decide la cadencia: cada hora para datos volátiles, cada
  noche para servidores, cada semana para archivos.
- La **ventana de programación** restringe las horas en las que una ejecución
  programada puede arrancar. Úsala para mantener los backups fuera del horario
  laboral, fuera de la franja de mantenimiento y fuera de la ventana reservada a
  la réplica.
- Los jobs toman bloqueos anti-concurrencia por agente (y por VM), así que un
  plan no puede solaparse consigo mismo en la misma máquina.
- **Backup now** ejecuta fuera de la programación a propósito: ignora la ventana,
  pero usa el mismo destino y la misma retención.

### Grupos con jerarquía

Los grupos pueden contener otros grupos, y un plan asignado a un padre aplica a
todos sus descendientes. Así un único plan protege una capa entera — todos los
servidores web de una delegación, todas las estaciones de una sede — sin crear
un plan por máquina.

| Asignación | Efecto |
|---|---|
| Plan en un grupo | Aplica al grupo y a todos los grupos anidados |
| Plan en un equipo | Aplica solo a ese equipo |
| Dos planes en el mismo equipo | Se ejecutan ambos; cada uno conserva sus puntos y su retención |

Como la herencia sigue el árbol, si mueves una máquina de grupo hereda los
planes de su nuevo padre. Revisa la lista de planes efectivos en la ficha del
equipo tras reorganizar grupos; una máquina puede acabar con más backups de los
previstos, no con menos.

## Retención GFS

GFS (abuelo-padre-hijo) mantiene una escalera de copias que se va rarificando en
lugar de guardar todas las ejecuciones. BDR la aplica por plan y por agente, con
estos valores por defecto:

| Clase | Copias conservadas | Propósito típico |
|---|---|---|
| Diarias | 7 | Deshacer un mal cambio de esta semana |
| Semanales | 4 | Retrotraerse un mes |
| Mensuales | 6 | Retrotraerse medio año |
| Anuales | 1 | Una copia para auditorías o el ejercicio fiscal |

La política es configurable por plan. Las reglas que siempre se cumplen:

- El punto de restauración **más reciente** se conserva siempre, pase lo que
  pase con la escalera.
- La limpieza se ejecuta tras cada backup y de nuevo durante el mantenimiento
  del repositorio.
- Un punto con **verificación pendiente** o **fijado** (`pin`) por un operador
  nunca lo borra la retención.
- Un punto dentro de un periodo de Object Lock no se borra hasta que expira el
  bloqueo, diga lo que diga la política.
- Los puntos de imagen, VM y bases de datos siguen sus propias cadenas; un
  punto que es base de una cadena no puede eliminarse mientras existan
  dependientes.

### Configurarla en el panel

1. **Plans → Create plan** (o edita uno existente).
2. Elige el tipo de carga y el destino.
3. Define el cron y, si hace falta, la ventana de programación.
4. Define las clases de retención: diaria, semanal, mensual, anual.
5. Asigna el plan a un equipo o a un grupo y lanza una primera copia.

Los cambios de retención se aplican en las siguientes pasadas de limpieza.
Acortarla no borra nada de forma retroactiva hasta la siguiente limpieza;
alargarla no resucita puntos que ya se podaron.

## Retención y deduplicación

Deduplicación y retención interactúan de una forma que sorprende a los
operadores: borrar puntos de restauración es barato, pero no devuelve espacio
inmediatamente.

| Acción | Qué le pasa a los datos |
|---|---|
| Borrar un punto de restauración | Desaparece su snapshot o manifiesto; los bloques que otros puntos siguen referenciando se quedan |
| Borrar los puntos más antiguos de un plan | Los bloques compartidos permanecen mientras algún punto superviviente los referencie |
| La retención poda automáticamente | Igual que arriba, según la programación |
| Mantenimiento del repositorio (GC) | Reclama los bloques que ya no referencia ningún snapshot |
| Borrar el repositorio entero | Todo, incluida la base de la que dependen todos los snapshots |

Consecuencias prácticas:

- Un repositorio que parece sobredimensionado tras un cambio de retención
  normalmente necesita una pasada de mantenimiento, no una limpieza manual.
- El mantenimiento necesita espacio libre propio; planifica capacidad para él,
  no solo para los backups.
- **No borres ficheros del repositorio a mano** para "hacer sitio". El
  repositorio es un almacén direccionado por contenido: quitar packs rompe
  todos los snapshots que los referencian, incluidos los que la retención
  estaba conservando.

:::caution[No limpies el repositorio durante un incidente]
Si sospechas de ransomware o de una cuenta comprometida, no borres, podas ni
"repares" el repositorio. Aísla las máquinas afectadas, verifica el bloqueo y
las versiones, identifica el último punto limpio y restáuralo en una red
aislada. La limpieza llega después del incidente, con la evidencia conservada.
:::

## Inmutabilidad con Object Lock

Cuando el destino es S3 con Object Lock, cada objeto recibe un periodo de
retención **en el momento de la subida**. Borrar un punto de restauración dentro
de ese periodo se deniega; con `GOVERNANCE` una credencial privilegiada puede
saltárselo, con `COMPLIANCE` nadie puede.

Eso cambia la forma de planificar la retención:

- El periodo de bloqueo debe ser **al menos tan largo como la ventana GFS** que
  prometes. Un bloqueo que expira antes deja borrables las copias más antiguas;
  uno que dura más deja versiones que no puedes borrar y sigues pagando.
- En cadenas de imagen y VM, el bloqueo se fija por blob, no por cadena. Ajusta
  la retención del destino a la vida de la cadena, o los blobs heredados del
  full pueden expirar antes que los incrementales que los necesitan — una
  restauración entonces falla limpiamente por un blob ausente en lugar de
  devolver datos malos.
- La retención consciente de cadenas está en el roadmap; hasta que llegue, la
  vida de la cadena es una decisión del operador, no algo que la política
  calcule por ti.
- Object Lock protege frente a credenciales de API robadas y a una cuenta de
  backup comprometida, no frente a una cuenta del proveedor totalmente
  comprometida.

:::tip[Dos números, una decisión]
Decide la escalera GFS y el periodo de bloqueo a la vez, anota ambos y revísalos
cuando el crecimiento del repositorio cruce un umbral. La mayoría de problemas
de coste con Object Lock son un bloqueo que nadie alineó con la política de
retención.
:::

## Revisar el uso desde el panel

El panel muestra el tamaño y el crecimiento del repositorio por destino, y
alerta cuando un repositorio cruza su umbral de capacidad. Vigila tres señales:

| Señal | Qué suele significar |
|---|---|
| Crecimiento sostenido tras cambiar la retención | El mantenimiento aún no ha reclamado bloques, o el bloqueo dura más que la política |
| Salto repentino tras un plan nuevo | Una carga grande o un ratio de dedup bajo; revisa qué incluye el plan |
| Crecimiento que supera a los datos | Faltan exclusiones (cachés, temporales, pagefiles) o hay muchos cambios pequeños en ficheros grandes |

El dimensionamiento sigue la misma lógica que el diseño de almacenamiento:
datos únicos divididos por el ratio de dedup, más la sobrecarga del repositorio,
más las versiones de retención y bloqueo, más margen para el mantenimiento. Mide
el ratio por carga en lugar de asumirlo; es la variable más sensible de la
estimación.

## Checklist de retención

| Comprobación | Por qué |
|---|---|
| Todo plan tiene una retención explícita | Los valores por defecto son un punto de partida, no una política |
| El punto más reciente se conserva siempre | La retención nunca deja una máquina sin protección |
| Las cargas críticas guardan una copia mensual | El ransomware y la corrupción silenciosa se descubren tarde |
| Periodo de bloqueo alineado con GFS | Evita almacenamiento no borrable y caducidades prematuras |
| Alerta de capacidad configurada | Un repositorio lleno deja de proteger, aunque no corrompa |
| Verificación programada antes de podar | No podes la única copia que nunca has probado |

Para demostrar que lo que conserva la retención se recupera de verdad, sigue con
[Verificación de recuperabilidad](/bdr/docs/es/recovery/verification/). Para ver dónde viven las
copias, véase [Motores de almacenamiento](/bdr/docs/es/recovery/storage-engines/).
