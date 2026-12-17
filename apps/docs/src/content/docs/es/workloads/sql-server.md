---
title: SQL Server
description: Backups nativos de SQL Server orquestados por el agente BDR — FULL/DIFF/LOG/COPY_ONLY con COMPRESSION+CHECKSUM, cadenas LSN y PITR.
sidebar:
  order: 2
---

BDR protege Microsoft SQL Server con el **mecanismo nativo de backup** del
propio motor de base de datos, no con una copia a nivel de fichero del
directorio de datos. El motor corre **dentro del agente BDR instalado en el
servidor SQL**: el agente ejecuta el T-SQL, SQL Server escribe los ficheros
nativos `.bak`/`.trn` en una carpeta de staging local y el agente los
transfiere al destino (S3, SMB o una ruta local, con Object Lock GOVERNANCE
opcional) y los registra en el catálogo con los metadatos necesarios para
restaurar.

Con este diseño, el motor de base de datos manda en su propia consistencia.
BDR no reinventa el backup de SQL Server: lo orquesta, lo programa, lo
verifica y lo hace restaurable.

## Backups nativos, no copias de ficheros

Las copias de ficheros `.mdf`/`.ldf` en caliente son inconsistentes y no
permiten restaurar una base concreta ni un punto en el tiempo. Los backups
nativos sí:

- restauran **una base de datos** sin tocar el resto de la instancia;
- reconstruyen la **cadena FULL → DIFF → LOG** y recuperan hasta un momento
  exacto (PITR);
- se verifican con `VERIFYONLY` y la propia base se comprueba con
  `DBCC CHECKDB`.

## Requisitos en el servidor

1. **Agente BDR** instalado en el servidor SQL. El servicio corre como
   `LocalSystem`, así que conecta a SQL Server con autenticación de Windows
   (SSPI) como `NT AUTHORITY\SYSTEM`.
2. **Login y permisos** — el conjunto mínimo validado:

```sql
CREATE LOGIN [NT AUTHORITY\SYSTEM] FROM WINDOWS;  -- si no existe ya
ALTER SERVER ROLE dbcreator     ADD MEMBER [NT AUTHORITY\SYSTEM]; -- VERIFYONLY/RESTORE
-- por base de datos: db_backupoperator (o sysadmin en el laboratorio)
```

3. **Carpeta de staging** — automática: el agente lee el `BackupDirectory` de
   la instancia en el registro. Para sobreescribirla, define la variable de
   entorno del servicio y concede permiso de escritura a la cuenta de servicio
   de SQL:

```powershell
reg add "HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent" /v Environment /t REG_MULTI_SZ /d "BDR_SQL_STAGING=C:\bdr-sql-staging" /f
icacls C:\bdr-sql-staging /grant "NT Service\MSSQLSERVER:(OI)(CI)M" /t
```

Tras una transferencia correcta el agente elimina el fichero de staging; si la
transferencia falla, el fichero se queda en staging y el job se reintenta sin
pedir a SQL Server que regenere el backup.

## Descubrimiento e inventario

En el panel, elige el agente y **las instancias se descubren automáticamente**:
el selector de bases de datos se rellena solo. Por instancia, el inventario
registra la versión, la edición y cada base de datos con su modelo de
recuperación y su estado.

Las bases de sistema (`master`, `model`, `msdb`) entran en el inventario;
`tempdb` queda excluida del inventario protegible. SQL Server Express está
soportado: la programación nunca depende de SQL Server Agent.

## Tipos de backup

| Tipo | Comando nativo | Papel en la cadena |
|---|---|---|
| FULL | `BACKUP DATABASE` | Copia base de toda la base de datos |
| DIFF | `BACKUP DATABASE ... WITH DIFFERENTIAL` | Cambios desde el último full |
| LOG | `BACKUP LOG` | Log de transacciones desde el último backup de log; habilita el PITR |
| COPY_ONLY | `WITH COPY_ONLY` | Copia puntual que no rompe la cadena |

Todos los tipos se ejecutan con **COMPRESSION y CHECKSUM** activados por
defecto. Tras cada backup, el agente registra tipo, fecha, tamaño, checksum y
los valores de LSN que definen la cadena, para que el panel calcule por ti las
secuencias de restauración.

## Planes programados y verificación

Los planes combinan una programación cron para los backups con una segunda
expresión cron (`verify_cron`) para la verificación programada:

- `RESTORE VERIFYONLY` se ejecuta sobre los backups transferidos y el
  resultado queda guardado con cada backup en el catálogo.
- **CheckDB** ejecuta `DBCC CHECKDB` desde el panel y lanza una alerta si
  detecta corrupción.
- Las alertas cubren además backups fallidos, verificaciones fallidas y
  backups cifrados cuyo certificado no está en custodia.

:::tip[Verifica con programación, no por corazonada]
Un backup que nunca se ha verificado es una esperanza, no un backup. Ponle un
`verify_cron` a cada plan y deja que el catálogo muestre el estado de
verificación de cada punto de restauración.
:::

## Cifrado nativo y custodia de certificados

Los backups pueden cifrarse de forma nativa (`WITH ENCRYPTION`, donde la
edición lo soporta). El certificado de cifrado se registra como un elemento de
recuperación independiente: sus ficheros `.cer`/`.pvk` quedan sellados en la
custodia de claves del plano de control. El panel avisa si existe un backup
cifrado sin su certificado en custodia — sin ese certificado, el backup no se
puede restaurar.

## Cadenas de restauración y PITR

Para bases de datos en modelo de recuperación **Full**, la cadena funciona así:

```text
FULL (base) ──► DIFF (cambios desde el full) ──► LOG 1 ──► LOG 2 ──► ... ──► LOG n
            cada pieza se encadena por LSN y se valida antes de restaurar
```

Para recuperar una base hasta las 14:30, el motor restaura el último full
anterior a esa hora con `NORECOVERY`, después el diferencial y después los
backups de log en orden — aplicando `STOPAT` al final y cerrando con
`WITH RECOVERY`:

```sql
RESTORE DATABASE [MiBaseDatos]
FROM DISK = N'D:\Staging\MiBaseDatos_FULL.bak'
WITH
    NORECOVERY,
    MOVE N'MiBaseDatos' TO N'D:\Data\MiBaseDatos.mdf',
    MOVE N'MiBaseDatos_log' TO N'D:\Data\MiBaseDatos_log.ldf';

RESTORE DATABASE [MiBaseDatos]
FROM DISK = N'D:\Staging\MiBaseDatos_LOG.trn'
WITH
    RECOVERY,
    STOPAT = N'2026-11-19T14:30:00';
```

Esto no lo ejecutas a mano: el panel calcula la cadena FULL→DIFF→LOG con
continuidad de LSN para el punto de restauración que elijas y la ejecuta.

## Restaurar una base de datos

Desde el panel:

1. Elige la instancia y la base de datos de origen.
2. Elige el punto de restauración: el último, o una fecha y hora exactas
   (PITR).
3. Elige el destino: la misma instancia u otra, con `WITH REPLACE` y `MOVE`
   para reubicar los ficheros de datos y de log. La base restaurada puede
   tener otro nombre.
4. Revisa el preflight: la cadena se valida antes de ejecutar, el destino debe
   correr la misma versión de SQL Server o una más reciente, y se comprueba el
   espacio para los ficheros de datos y de log.
5. Confirma. Toda restauración exige confirmación explícita y queda registrada
   en el log de auditoría.

## El runbook de `master`

Restaurar la base `master` no es a propósito una operación de un clic: exige
arrancar la instancia en modo usuario único a mano, y el motor se niega a
hacerlo automáticamente. El runbook `bdr-sql runbook-master` te guía paso a
paso por el procedimiento.

## La CLI de laboratorio `bdr-sql`

Para trabajo directo sobre el servidor, el asistente `bdr-sql` cubre
discover / inventory / backup / chain / restore / health y se publica como
asset de release:
[github.com/juansoler/bdr/releases](https://github.com/juansoler/bdr/releases).

Los backups lógicos de PostgreSQL están en [PostgreSQL](/bdr/docs/es/workloads/postgresql/). Para
protección a nivel de fichero, véase [Ficheros Windows y VSS](/bdr/docs/es/workloads/files-vss/);
para máquinas completas, [Bare metal e imagen completa](/bdr/docs/es/workloads/bare-metal/).
