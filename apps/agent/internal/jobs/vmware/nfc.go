// Gestión del lease NFC de exportación (ExportVm): apertura, lista de
// dispositivos, descarga en streaming y liberación garantizada. Las
// transferencias NFC están acotadas por el semáforo por host
// (max_concurrent_nfc) para no agotar hostd.
package vmware

import (
	"context"
	"io"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/vmware/govmomi/nfc"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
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
	export := &NFCExport{client: c}
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	leaseRef, err := vm.Export(ctx)
	if err != nil {
		release()
		return nil, Classify(err, c.URL)
	}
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

// DeviceForDeviceKey devuelve la URL del dispositivo con esa clave de
// dispositivo (el campo Key del lease es la clave del dispositivo en texto).
func (e *NFCExport) DeviceForDeviceKey(deviceKey int32) *types.HttpNfcLeaseDeviceUrl {
	want := strconv.FormatInt(int64(deviceKey), 10)
	for i := range e.Devices {
		if e.Devices[i].Key == want {
			return &e.Devices[i]
		}
	}
	return nil
}

// Open abre el flujo de descarga de un dispositivo (disco). Devuelve el
// lector (raw o streamOptimized decodificado) y el tamaño del flujo.
func (e *NFCExport) Open(ctx context.Context, dev *types.HttpNfcLeaseDeviceUrl) (io.Reader, int64, error) {
	u, err := url.Parse(dev.Url)
	if err != nil {
		return nil, 0, Errorf(CodeNFC, "URL del dispositivo NFC inválida: %v", err)
	}
	// La URL de hostd puede ser distinta del endpoint SOAP: fija la huella
	// del certificado del host si el lease la aporta (verificación TLS sin CA).
	if dev.SslThumbprint != "" {
		e.client.vim().SetThumbprint(u.Host, dev.SslThumbprint)
	}
	dl := &soap.Download{}
	rc, size, err := e.client.vim().Download(ctx, u, dl)
	if err != nil {
		return nil, 0, Classify(err, e.client.URL)
	}
	reader, streamSize, _, err := OpenDiskStream(rc)
	if err != nil {
		_ = rc.Close()
		return nil, 0, err
	}
	if streamSize == 0 {
		streamSize = size
	}
	return reader, streamSize, nil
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
