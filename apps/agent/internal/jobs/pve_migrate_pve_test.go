package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
	"github.com/juansoler/bdr/packages/migratestream"
)

type pipeStreamClient struct {
	pr *io.PipeReader
	pw *io.PipeWriter
}

func newPipeStreamClient() *pipeStreamClient {
	pr, pw := io.Pipe()
	return &pipeStreamClient{pr: pr, pw: pw}
}

func (p *pipeStreamClient) PushMigrateStream(ctx context.Context, sessionID string, body io.Reader) error {
	_, err := io.Copy(p.pw, body)
	if err != nil {
		_ = p.pw.CloseWithError(err)
		return err
	}
	return p.pw.Close()
}

func (p *pipeStreamClient) PullMigrateStream(ctx context.Context, sessionID string) (io.ReadCloser, error) {
	return p.pr, nil
}

type fakeRecvDiskTarget struct {
	buf   []byte
	seeks int
}

func (f *fakeRecvDiskTarget) WriteAt(p []byte, off int64) (int, error) {
	copy(f.buf[off:], p)
	return len(p), nil
}

func (f *fakeRecvDiskTarget) SeekZero(off, length int64) error {
	f.seeks++
	return nil
}

type fakeRecvProvisioner struct {
	targets   map[string]*fakeRecvDiskTarget
	destroyed bool
	finalized bool
}

func (f *fakeRecvProvisioner) AllocateAndCreate(ctx context.Context, hdr migratestream.Header, payload contracts.MigratePVERecvJobPayload) (
	int, string, func(string), func() error,
	func(d migratestream.DiskHeader) (migratestream.DiskTarget, func() error, error), error) {

	f.targets = make(map[string]*fakeRecvDiskTarget, len(hdr.Disks))
	for _, d := range hdr.Disks {
		f.targets[d.Key] = &fakeRecvDiskTarget{buf: make([]byte, d.VirtualBytes)}
	}
	destroy := func(string) { f.destroyed = true }
	finalize := func() error { f.finalized = true; return nil }
	openDisk := func(d migratestream.DiskHeader) (migratestream.DiskTarget, func() error, error) {
		return f.targets[d.Key], func() error { return nil }, nil
	}
	return 205, payload.TargetName, destroy, finalize, openDisk, nil
}

func TestMigratePVESendRecvEndToEnd(t *testing.T) {
	srcRunner := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))
	dstRunner := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))

	// 2 MiB: 1 MiB datos + 1 MiB ceros (para verificar zero-skipping).
	d0 := make([]byte, 2*1024*1024)
	for i := 0; i < 1024*1024; i++ {
		d0[i] = byte((i*13 + 5) % 251)
	}
	prep := &preparedPVEDisks{
		Name: "app-pve",
		Config: map[string]string{
			"name":   "app-pve",
			"cores":  "4",
			"memory": "4096",
		},
		Disks: []vmDisk{
			{Key: "scsi0", Volid: "local-lvm:vm-100-disk-0", Virtual: int64(len(d0))},
		},
		Consistency: "cold_shutdown",
		cleanup:     func() {},
	}

	stream := newPipeStreamClient()
	prov := &fakeRecvProvisioner{}

	var (
		wg      sync.WaitGroup
		sendRaw json.RawMessage
		sendErr error
		recvRaw json.RawMessage
		recvErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		sendRaw, sendErr = srcRunner.migratePVESendWithOpener(
			context.Background(),
			stream,
			contracts.MigratePVESendJobPayload{InstanceID: "pve-1", VMID: 100, SessionID: "sess-1"},
			prep,
			func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error) {
				return io.NopCloser(bytes.NewReader(d0)), int64(len(d0)), func() {}, nil
			},
			func(int, string, int64) {},
		)
	}()
	go func() {
		defer wg.Done()
		recvRaw, recvErr = dstRunner.migratePVERecvWithProvisioner(
			context.Background(),
			stream,
			contracts.MigratePVERecvJobPayload{InstanceID: "pve-2", TargetStorage: "local-zfs", TargetName: "app-migrated", SessionID: "sess-1"},
			prov,
			func(int, string, int64) {},
		)
	}()
	wg.Wait()

	if sendErr != nil {
		t.Fatalf("MigratePVESend: %v", sendErr)
	}
	if recvErr != nil {
		t.Fatalf("MigratePVERecv: %v", recvErr)
	}

	var sRes contracts.MigratePVESendJobResult
	var rRes contracts.MigratePVERecvJobResult
	_ = json.Unmarshal(sendRaw, &sRes)
	_ = json.Unmarshal(recvRaw, &rRes)

	if sRes.BytesSentWire >= sRes.BytesSentRaw {
		t.Fatalf("expected wire bytes (%d) < raw bytes (%d)", sRes.BytesSentWire, sRes.BytesSentRaw)
	}
	if rRes.TargetVMID != 205 || rRes.TargetName != "app-migrated" || !prov.finalized || prov.destroyed {
		t.Fatalf("unexpected recv state: res=%+v finalized=%v destroyed=%v", rRes, prov.finalized, prov.destroyed)
	}
	gotTarget := prov.targets["scsi0"]
	if gotTarget.seeks != 1 {
		t.Fatalf("expected 1 zero-seek, got %d", gotTarget.seeks)
	}
	if !bytes.Equal(gotTarget.buf, d0) {
		t.Fatalf("migrated disk content mismatch")
	}
	sum := sha256.Sum256(d0)
	if rRes.Disks[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 mismatch")
	}
}

type fakeLocalMigrator struct {
	recvCalled bool
}

func (f *fakeLocalMigrator) MigratePVEToVMware(ctx context.Context, vmTarget *contracts.VMwareCredentials, payload contracts.MigratePVEToVMwareJobPayload, progress func(int, string, int64)) (json.RawMessage, error) {
	return nil, nil
}

func (f *fakeLocalMigrator) MigratePVESend(ctx context.Context, stream MigrateStreamClient, payload contracts.MigratePVESendJobPayload, progress func(int, string, int64)) (json.RawMessage, error) {
	if err := stream.PushMigrateStream(ctx, payload.SessionID, bytes.NewReader([]byte("LOCAL-STREAM"))); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"session_id":"local"}`), nil
}

func (f *fakeLocalMigrator) MigratePVERecv(ctx context.Context, stream MigrateStreamClient, payload contracts.MigratePVERecvJobPayload, progress func(int, string, int64)) (json.RawMessage, error) {
	f.recvCalled = true
	rc, err := stream.PullMigrateStream(ctx, payload.SessionID)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	if string(b) != "LOCAL-STREAM" {
		return nil, io.ErrUnexpectedEOF
	}
	return json.RawMessage(`{"target_vmid":301,"target_name":"local-ok"}`), nil
}

func TestExecutorLocalSameAgentMigration(t *testing.T) {
	exec := NewExecutor(&fakeRunner{}, logging.NewWithWriter(io.Discard, "error"))
	mig := &fakeLocalMigrator{}
	exec.SetVMMigrator(mig)

	payload, _ := json.Marshal(contracts.MigratePVESendJobPayload{
		InstanceID: "pve-1",
		VMID:       100,
		SessionID:  "local-1",
		LocalRecv: &contracts.MigratePVERecvJobPayload{
			InstanceID:    "pve-1",
			TargetStorage: "local-lvm",
			TargetVMID:    301,
			SessionID:     "local-1",
		},
	})
	raw, err := exec.Execute(context.Background(), contracts.JobView{
		ID:      "job-local-1",
		Type:    contracts.JobTypeMigratePVESend,
		Payload: payload,
	}, RunOptions{})
	if err != nil {
		t.Fatalf("Execute local migration: %v", err)
	}
	if !mig.recvCalled {
		t.Fatal("expected MigratePVERecv to be invoked")
	}
	if !bytes.Contains(raw, []byte(`"target_vmid":301`)) {
		t.Fatalf("expected recv result, got %s", raw)
	}
}

type fakeLocalErrorMigrator struct {
	sendFn func(context.Context, MigrateStreamClient, func(int, string, int64)) (json.RawMessage, error)
	recvFn func(context.Context, MigrateStreamClient, func(int, string, int64)) (json.RawMessage, error)
}

func (f *fakeLocalErrorMigrator) MigratePVEToVMware(context.Context, *contracts.VMwareCredentials, contracts.MigratePVEToVMwareJobPayload, func(int, string, int64)) (json.RawMessage, error) {
	return nil, nil
}

func (f *fakeLocalErrorMigrator) MigratePVESend(ctx context.Context, stream MigrateStreamClient, _ contracts.MigratePVESendJobPayload, progress func(int, string, int64)) (json.RawMessage, error) {
	return f.sendFn(ctx, stream, progress)
}

func (f *fakeLocalErrorMigrator) MigratePVERecv(ctx context.Context, stream MigrateStreamClient, _ contracts.MigratePVERecvJobPayload, progress func(int, string, int64)) (json.RawMessage, error) {
	return f.recvFn(ctx, stream, progress)
}

func TestExecutorLocalSameAgentMigrationPropagatesSendError(t *testing.T) {
	exec := NewExecutor(&fakeRunner{}, logging.NewWithWriter(io.Discard, "error"))
	mig := &fakeLocalErrorMigrator{
		sendFn: func(ctx context.Context, _ MigrateStreamClient, prog func(int, string, int64)) (json.RawMessage, error) {
			prog(2, "connecting to VMware", 0)
			time.Sleep(15 * time.Millisecond)
			return nil, &CodeError{Code: "E_VALIDATION", Message: "sata max 6 disks"}
		},
		recvFn: func(ctx context.Context, stream MigrateStreamClient, prog func(int, string, int64)) (json.RawMessage, error) {
			prog(1, "waiting for source job 12345678 to stream", 0)
			rc, err := stream.PullMigrateStream(ctx, "local-err-1")
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			if _, err := migratestream.NewReader(rc); err != nil {
				return nil, &CodeError{Code: "E_STREAM", Message: "invalid migration stream header: " + err.Error()}
			}
			return json.RawMessage(`{}`), nil
		},
	}
	exec.SetVMMigrator(mig)

	payload, _ := json.Marshal(contracts.MigratePVESendJobPayload{
		InstanceID: "pve-1",
		VMID:       100,
		SessionID:  "local-err-1",
		LocalRecv: &contracts.MigratePVERecvJobPayload{
			InstanceID:    "pve-1",
			TargetStorage: "local-lvm",
			SessionID:     "local-err-1",
		},
	})
	var (
		mu   sync.Mutex
		msgs []string
	)
	_, err := exec.Execute(context.Background(), contracts.JobView{
		ID:      "job-local-err-1",
		Type:    contracts.JobTypeMigratePVESend,
		Payload: payload,
	}, RunOptions{
		Progress: func(p Progress) {
			mu.Lock()
			msgs = append(msgs, p.Message)
			mu.Unlock()
		},
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if code := ErrorCode(err); code != "E_VALIDATION" {
		t.Fatalf("expected E_VALIDATION, got %s (%v)", code, err)
	}
	if !strings.Contains(err.Error(), "sata max 6 disks") {
		t.Fatalf("expected sender message, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	sawSenderProg := false
	for _, m := range msgs {
		if strings.Contains(m, "waiting for source job") {
			t.Fatalf("unexpected misleading receiver wait message: %q", m)
		}
		if strings.Contains(m, "connecting to VMware") {
			sawSenderProg = true
		}
	}
	if !sawSenderProg {
		t.Fatalf("expected sender pre-stream progress message in %v", msgs)
	}
}

func TestExecutorLocalSameAgentMigrationPropagatesRecvError(t *testing.T) {
	exec := NewExecutor(&fakeRunner{}, logging.NewWithWriter(io.Discard, "error"))
	mig := &fakeLocalErrorMigrator{
		sendFn: func(ctx context.Context, stream MigrateStreamClient, _ func(int, string, int64)) (json.RawMessage, error) {
			pr, pw := io.Pipe()
			errCh := make(chan error, 1)
			go func() {
				errCh <- stream.PushMigrateStream(ctx, "local-err-2", pr)
			}()
			sw, err := migratestream.NewWriter(pw, migratestream.Header{
				VMName: "test-vm",
				Disks:  []migratestream.DiskHeader{{Index: 0, Key: "scsi0", VirtualBytes: 4096}},
			})
			if err != nil {
				_ = pw.CloseWithError(err)
				<-errCh
				return nil, err
			}
			_, _, werr := sw.WriteDisk(ctx, 0, bytes.NewReader(make([]byte, 4096)), 4096, nil)
			_ = pw.CloseWithError(werr)
			perr := <-errCh
			if werr != nil {
				return nil, &CodeError{Code: "E_STREAM", Message: werr.Error()}
			}
			return nil, perr
		},
		recvFn: func(ctx context.Context, stream MigrateStreamClient, _ func(int, string, int64)) (json.RawMessage, error) {
			rc, err := stream.PullMigrateStream(ctx, "local-err-2")
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			rd, err := migratestream.NewReader(rc)
			if err != nil {
				return nil, err
			}
			rd.Close()
			return nil, &CodeError{Code: "E_VM_CREATE", Message: "storage full"}
		},
	}
	exec.SetVMMigrator(mig)

	payload, _ := json.Marshal(contracts.MigratePVESendJobPayload{
		InstanceID: "pve-1",
		VMID:       100,
		SessionID:  "local-err-2",
		LocalRecv: &contracts.MigratePVERecvJobPayload{
			InstanceID:    "pve-1",
			TargetStorage: "local-lvm",
			SessionID:     "local-err-2",
		},
	})
	_, err := exec.Execute(context.Background(), contracts.JobView{
		ID:      "job-local-err-2",
		Type:    contracts.JobTypeMigratePVESend,
		Payload: payload,
	}, RunOptions{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if code := ErrorCode(err); code != "E_VM_CREATE" {
		t.Fatalf("expected E_VM_CREATE, got %s (%v)", code, err)
	}
}

func TestExecutorLocalSameAgentMigrationRecvFailsMidStreamNoDeadlock(t *testing.T) {
	exec := NewExecutor(&fakeRunner{}, logging.NewWithWriter(io.Discard, "error"))
	pveRunner := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))
	// Disco de 2 MiB (> 256 KiB de bufio.Writer) para que pw.Write bloquee
	// activamente si pr queda abierto tras fallar el receptor.
	const diskSize = 2 * 1024 * 1024
	mig := &fakeLocalErrorMigrator{
		sendFn: func(ctx context.Context, stream MigrateStreamClient, prog func(int, string, int64)) (json.RawMessage, error) {
			prep := &preparedPVEDisks{
				Name:   "vm-deadlock",
				Config: map[string]string{"name": "vm-deadlock"},
				Disks:  []vmDisk{{Key: "scsi0", Volid: "local-lvm:vm-100-disk-0", Virtual: diskSize}},
			}
			return pveRunner.migratePVESendWithOpener(
				ctx,
				stream,
				contracts.MigratePVESendJobPayload{InstanceID: "pve-1", VMID: 100, SessionID: "local-deadlock"},
				prep,
				func(context.Context, vmDisk) (io.ReadCloser, int64, func(), error) {
					return io.NopCloser(bytes.NewReader(make([]byte, diskSize))), diskSize, func() {}, nil
				},
				prog,
			)
		},
		recvFn: func(ctx context.Context, stream MigrateStreamClient, _ func(int, string, int64)) (json.RawMessage, error) {
			rc, err := stream.PullMigrateStream(ctx, "local-deadlock")
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			rd, err := migratestream.NewReader(rc)
			if err != nil {
				return nil, err
			}
			rd.Close()
			return nil, &CodeError{Code: "E_VM_CREATE", Message: "simulated write failure"}
		},
	}
	exec.SetVMMigrator(mig)

	payload, _ := json.Marshal(contracts.MigratePVESendJobPayload{
		InstanceID: "pve-1",
		VMID:       100,
		SessionID:  "local-deadlock",
		LocalRecv: &contracts.MigratePVERecvJobPayload{
			InstanceID:    "pve-1",
			TargetStorage: "local-lvm",
			SessionID:     "local-deadlock",
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := exec.Execute(ctx, contracts.JobView{
		ID:      "job-local-deadlock",
		Type:    contracts.JobTypeMigratePVESend,
		Payload: payload,
	}, RunOptions{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if ctx.Err() != nil {
		t.Fatalf("migration deadlocked until timeout: %v", ctx.Err())
	}
	if code := ErrorCode(err); code != "E_VM_CREATE" {
		t.Fatalf("expected E_VM_CREATE, got %s (%v)", code, err)
	}
}
