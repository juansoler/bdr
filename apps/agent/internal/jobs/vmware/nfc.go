// Gestión del lease NFC de exportación (ExportVm): apertura, lista de
// dispositivos, descarga en streaming y liberación garantizada. Las
// transferencias NFC están acotadas por el semáforo por host
// (max_concurrent_nfc) para no agotar hostd.
package vmware

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vmware/govmomi/nfc"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/juansoler/bdr/packages/contracts"
)

// NFCExport gestiona un lease de exportación activo.
type NFCExport struct {
	client  *Client
	lease   *nfc.Lease
	Devices []types.HttpNfcLeaseDeviceUrl

	releaseNFC func() // plaza del semáforo tomada en ExportVM
	percent    atomic.Int32
	stopTick   context.CancelFunc
}

// exportProgressTick es el intervalo de renovación del lease durante la
// exportación (hostd caduca leases inactivos en ~5 min).
const exportProgressTick = 15 * time.Second

// ExportVM abre un lease ExportVm para la VM (moref) y espera a Ready.
// El llamante DEBE cerrar con Close (Complete o Abort) y mantener el
// progreso vía SetProgress.
func (c *Client) ExportVM(ctx context.Context, moref string) (*NFCExport, error) {
	// Semáforo NFC por host: una sola operación de export por plaza.
	release, err := c.AcquireNFC(ctx)
	if err != nil {
		return nil, err
	}
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	leaseRef, err := vm.Export(ctx)
	if err != nil {
		release()
		return nil, Classify(err, c.URL)
	}
	return exportFromLease(ctx, c, release, leaseRef)
}

// ExportVMSnapshot abre un lease de exportación de UN SNAPSHOT concreto de
// la VM (flujo de fase 5: snapshot BDR → export → delete). El snapshot
// congela el estado de los discos en el momento de su creación.
func (c *Client) ExportVMSnapshot(ctx context.Context, moref string, snapRef *types.ManagedObjectReference) (*NFCExport, error) {
	release, err := c.AcquireNFC(ctx)
	if err != nil {
		return nil, err
	}
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	leaseRef, err := vm.ExportSnapshot(ctx, snapRef)
	if err != nil {
		release()
		return nil, Classify(err, c.URL)
	}
	return exportFromLease(ctx, c, release, leaseRef)
}

// exportFromLease espera Ready y prepara el NFCExport con la renovación
// periódica del lease.
func exportFromLease(ctx context.Context, c *Client, release func(), leaseRef *nfc.Lease) (*NFCExport, error) {
	export := &NFCExport{client: c}
	export.lease = leaseRef
	export.releaseNFC = release
	// Espera a Ready y lee los device URLs.
	props, err := export.lease.Properties(ctx)
	if err != nil {
		export.Fail(ctx, err.Error())
		return nil, Classify(err, c.URL)
	}
	if props.State != types.HttpNfcLeaseStateReady {
		errMsg := "el lease NFC no está Ready"
		if props.Error != nil && props.Error.LocalizedMessage != "" {
			errMsg = props.Error.LocalizedMessage
		}
		export.Fail(ctx, errMsg)
		return nil, Errorf(CodeNFC, "lease NFC en estado %s: %s", props.State, errMsg)
	}
	export.Devices = props.Info.DeviceUrl
	// Renovación periódica del lease con el progreso actual.
	tickCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	export.stopTick = stop
	go func() {
		ticker := time.NewTicker(exportProgressTick)
		defer ticker.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case <-ticker.C:
				pctx, cancel := context.WithTimeout(tickCtx, 10*time.Second)
				_ = export.lease.Progress(pctx, export.percent.Load())
				cancel()
			}
		}
	}()
	return export, nil
}

// SetProgress actualiza el porcentaje para la renovación del lease.
func (e *NFCExport) SetProgress(percent int32) { e.percent.Store(percent) }

// DeviceForDisk devuelve la URL del dispositivo correspondiente al disco
// indicado del inventario. Mapeo robusto para ESXi standalone y vCenter:
//   - vCenter: el campo Key del lease es el device key numérico.
//   - ESXi standalone: Key es una ruta del tipo "/5/ParaVirtualSCSIController0:0"
//     (sin el device key de la config): se empareja por ORDEN — hostd emite
//     los DeviceUrl de los discos de la VM ordenados por device key. Los
//     discos no respaldables (RDM…) también aparecen en el lease: se mapean
//     contra TODOS los discos virtuales de la VM.
func (e *NFCExport) DeviceForDisk(disk contracts.VMwareDiskMeta, allDisks []contracts.VMwareDiskMeta) *types.HttpNfcLeaseDeviceUrl {
	// 1) Matching numérico directo (vCenter).
	want := strconv.FormatInt(int64(disk.DeviceKey), 10)
	for i := range e.Devices {
		if e.Devices[i].Key == want {
			return &e.Devices[i]
		}
	}
	// 2) Matching por orden: discos de la VM ordenados por device key ↔
	// DeviceUrl en el orden dado por hostd (orden natural numérico por unidad,
	// p. ej. ":2" antes de ":10", filtrando entradas no-disco).
	sorted := make([]contracts.VMwareDiskMeta, len(allDisks))
	copy(sorted, allDisks)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].DeviceKey < sorted[j].DeviceKey })
	devices := make([]types.HttpNfcLeaseDeviceUrl, 0, len(e.Devices))
	for _, d := range e.Devices {
		if d.Disk != nil && !*d.Disk {
			continue
		}
		devices = append(devices, d)
	}
	sort.Slice(devices, func(i, j int) bool { return naturalLess(devices[i].Key, devices[j].Key) })
	idx := -1
	for i := range sorted {
		if sorted[i].DeviceKey == disk.DeviceKey {
			idx = i
			break
		}
	}
	if idx >= 0 && idx < len(devices) {
		return &devices[idx]
	}
	return nil
}

// naturalLess compara dos cadenas ordenando segmentos numéricos por su valor
// entero en vez de orden lexicográfico (p. ej. "...:2" < "...:10").
func naturalLess(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ca, cb := a[ia], b[ib]
		da := ca >= '0' && ca <= '9'
		db := cb >= '0' && cb <= '9'
		if da && db {
			ea := ia
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			eb := ib
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			// Mismo valor numérico: desempata por longitud con ceros a la izquierda.
			if ea-ia != eb-ib {
				return (ea - ia) < (eb - ib)
			}
			ia, ib = ea, eb
			continue
		}
		if ca != cb {
			return ca < cb
		}
		ia++
		ib++
	}
	return len(a[ia:]) < len(b[ib:])
}

type nfcDiskReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *nfcDiskReadCloser) Close() error {
	if r.closer != nil {
		return r.closer.Close()
	}
	return nil
}

// Open abre el flujo de descarga de un dispositivo (disco). Devuelve el
// lector (raw o streamOptimized decodificado) y el tamaño del flujo.
func (e *NFCExport) Open(ctx context.Context, dev *types.HttpNfcLeaseDeviceUrl) (io.Reader, int64, error) {
	rawURL := dev.Url
	// ESXi standalone emite el device URL con host comodín ("https://*/ha-nfc/…"):
	// hay que sustituirlo por el host real del endpoint conectado.
	if i := strings.Index(rawURL, "://"); i >= 0 {
		rest := rawURL[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 && strings.Contains(rest[:j], "*") {
			rawURL = rawURL[:i+3] + e.clientURLHost() + rest[j:]
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, Errorf(CodeNFC, "URL del dispositivo NFC inválida: %v", err)
	}
	// La descarga NFC va al hostd del ESXi (o del host de la VM en vCenter):
	// fija la huella que el lease aporta (SHA-256 o SHA-1) para verificar el
	// certificado del host sin CA pública.
	if dev.SslThumbprint != "" {
		e.client.vim().SetThumbprint(u.Host, dev.SslThumbprint)
	} else if dev.SslCertificate != "" {
		// Sin huella pero con el PEM del certificado: pin directo.
		e.client.vim().SetThumbprint(u.Host, soapThumbprintFromPEM(dev.SslCertificate))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, 0, Errorf(CodeNFC, "crear petición NFC: %v", err)
	}
	if ua := e.client.vim().UserAgent; ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	dlClient := e.client.vim().Client.Client
	dlClient.Timeout = 0
	res, err := dlClient.Do(req)
	if err != nil {
		return nil, 0, Classify(err, e.client.URL)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, 0, Errorf(CodeNFC, "descarga NFC %s: %s", u.Path, res.Status)
	}
	rc, size := res.Body, res.ContentLength
	reader, streamSize, _, err := OpenDiskStream(rc)
	if err != nil {
		_ = rc.Close()
		return nil, 0, err
	}
	if streamSize == 0 {
		streamSize = size
	}
	return &nfcDiskReadCloser{Reader: reader, closer: rc}, streamSize, nil
}

// clientURLHost devuelve el host (sin puerto si es el defecto) del endpoint
// conectado, para sustituir el comodín de las URLs NFC.
func (e *NFCExport) clientURLHost() string {
	h := e.client.vim().URL().Host
	if !strings.Contains(h, ":") {
		return h
	}
	return h
}

// soapThumbprintFromPEM calcula la huella SHA-1 (formato govmomi) del primer
// certificado de un PEM.
func soapThumbprintFromPEM(pemData string) string {
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return soap.ThumbprintSHA1(cert)
}

// Close completa el lease (éxito). Seguro llamarlo varias veces.
func (e *NFCExport) Close(ctx context.Context) {
	if e.stopTick != nil {
		e.stopTick()
		e.stopTick = nil
	}
	if e.lease == nil {
		return
	}
	lease := e.lease
	e.lease = nil
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := lease.Complete(lctx); err != nil {
		_ = lease.Abort(lctx, nil)
	}
}

// abort aborta el lease (error). Interno: no cierra el semáforo.
func (e *NFCExport) abort(ctx context.Context, fault *types.LocalizedMethodFault) error {
	if e.stopTick != nil {
		e.stopTick()
		e.stopTick = nil
	}
	if e.lease == nil {
		return nil
	}
	lease := e.lease
	e.lease = nil
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return lease.Abort(lctx, fault)
}

// Fail aborta el lease y libera la plaza NFC (siempre en error paths).
func (e *NFCExport) Fail(ctx context.Context, reason string) {
	_ = e.abort(ctx, &types.LocalizedMethodFault{
		Fault: &types.RuntimeFault{},
	})
	if e.releaseNFC != nil {
		e.releaseNFC()
		e.releaseNFC = nil
	}
}

// CloseOK completa el lease y libera la plaza NFC.
func (e *NFCExport) CloseOK(ctx context.Context) {
	e.Close(ctx)
	if e.releaseNFC != nil {
		e.releaseNFC()
		e.releaseNFC = nil
	}
}
