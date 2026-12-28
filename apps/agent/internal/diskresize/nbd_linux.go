//go:build linux

package diskresize

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Constantes ioctl del subsistema Linux NBD (_IO(0xab, n)).
const (
	nbdSetSock       = 0xab00
	nbdSetBlkSize    = 0xab01
	nbdSetSize       = 0xab02
	nbdDoIt          = 0xab03
	nbdClearSock     = 0xab04
	nbdClearQue      = 0xab05
	nbdSetSizeBlocks = 0xab07
	nbdDisconnect    = 0xab08
	nbdSetFlags      = 0xab0a

	nbdFlagHasFlags  = 1 << 0
	nbdFlagSendFlush = 1 << 2
	nbdFlagSendTrim  = 1 << 5

	nbdRequestMagic = 0x25609513
	nbdReplyMagic   = 0x67446698

	nbdCmdRead  = 0
	nbdCmdWrite = 1
	nbdCmdDisc  = 2
	nbdCmdFlush = 3
	nbdCmdTrim  = 4

	nbdBlockSize = 4096
)

// AttachNBD expone dev (*CoWBlockDevice) como un dispositivo de bloque real
// /dev/nbdX usando un servidor NBD en proceso sobre socketpair Unix.
func AttachNBD(ctx context.Context, dev *CoWBlockDevice) (string, func(), error) {
	if dev == nil {
		return "", nil, fmt.Errorf("CoWBlockDevice is nil")
	}
	// Best-effort: cargar módulo nbd con particiones habilitadas.
	_ = exec.Command("modprobe", "nbd", "max_part=16").Run()

	var devPath string
	var nbdFile *os.File
	for i := 0; i < 16; i++ {
		name := fmt.Sprintf("nbd%d", i)
		if _, err := os.Stat(fmt.Sprintf("/sys/block/%s/pid", name)); err == nil {
			continue // ocupado
		}
		if sz := readIntFile(fmt.Sprintf("/sys/block/%s/size", name)); sz > 0 {
			continue
		}
		candidate := "/dev/" + name
		f, err := os.OpenFile(candidate, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		devPath = candidate
		nbdFile = f
		break
	}
	if nbdFile == nil {
		return "", nil, fmt.Errorf("no free /dev/nbd* device available (is the nbd kernel module loaded?)")
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		_ = nbdFile.Close()
		return "", nil, fmt.Errorf("create NBD socketpair: %w", err)
	}
	kernelFD, userFD := fds[0], fds[1]
	userConn := os.NewFile(uintptr(userFD), "bdr-nbd-server")

	nbdFD := int(nbdFile.Fd())
	blocks := uint64(dev.Size() / nbdBlockSize)
	if dev.Size()%nbdBlockSize != 0 {
		blocks++
	}
	if err := unix.IoctlSetInt(nbdFD, nbdSetBlkSize, nbdBlockSize); err != nil {
		_ = unix.Close(kernelFD)
		_ = userConn.Close()
		_ = nbdFile.Close()
		return "", nil, fmt.Errorf("NBD_SET_BLKSIZE on %s: %w", devPath, err)
	}
	if err := unix.IoctlSetInt(nbdFD, nbdSetSizeBlocks, int(blocks)); err != nil {
		// Fallback a NBD_SET_SIZE si el kernel no acepta NBD_SET_SIZE_BLOCKS.
		if err2 := unix.IoctlSetInt(nbdFD, nbdSetSize, int(dev.Size())); err2 != nil {
			_ = unix.Close(kernelFD)
			_ = userConn.Close()
			_ = nbdFile.Close()
			return "", nil, fmt.Errorf("NBD_SET_SIZE_BLOCKS on %s: %w", devPath, err)
		}
	}
	_ = unix.IoctlSetInt(nbdFD, nbdSetFlags, nbdFlagHasFlags|nbdFlagSendFlush|nbdFlagSendTrim)
	if err := unix.IoctlSetInt(nbdFD, nbdSetSock, kernelFD); err != nil {
		_ = unix.Close(kernelFD)
		_ = userConn.Close()
		_ = nbdFile.Close()
		return "", nil, fmt.Errorf("NBD_SET_SOCK on %s: %w", devPath, err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		serveNBD(userConn, dev)
	}()
	go func() {
		defer wg.Done()
		_ = unix.IoctlSetInt(nbdFD, nbdDoIt, 0)
	}()

	// Esperar a que el kernel registre el dispositivo y releer tabla de particiones.
	deadline := time.Now().Add(3 * time.Second)
	devName := strings.TrimPrefix(devPath, "/dev/")
	for time.Now().Before(deadline) {
		if _, err := os.Stat(fmt.Sprintf("/sys/block/%s/pid", devName)); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	rereadPartitionTable(ctx, devPath)
	time.Sleep(250 * time.Millisecond)

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = unix.IoctlSetInt(nbdFD, nbdDisconnect, 0)
			_ = unix.IoctlSetInt(nbdFD, nbdClearQue, 0)
			_ = unix.IoctlSetInt(nbdFD, nbdClearSock, 0)
			_ = userConn.Close()
			_ = unix.Close(kernelFD)
			_ = nbdFile.Close()
			wg.Wait()
		})
	}
	return devPath, cleanup, nil
}

func serveNBD(conn *os.File, dev *CoWBlockDevice) {
	var reqHdr [28]byte
	var repHdr [16]byte
	binary.BigEndian.PutUint32(repHdr[0:4], nbdReplyMagic)

	for {
		if _, err := io.ReadFull(conn, reqHdr[:]); err != nil {
			return
		}
		magic := binary.BigEndian.Uint32(reqHdr[0:4])
		if magic != nbdRequestMagic {
			return
		}
		cmdType := binary.BigEndian.Uint32(reqHdr[4:8]) & 0xffff
		handle := reqHdr[8:16]
		from := int64(binary.BigEndian.Uint64(reqHdr[16:24]))
		length := int64(binary.BigEndian.Uint32(reqHdr[24:28]))

		copy(repHdr[8:16], handle)

		switch cmdType {
		case nbdCmdRead:
			buf := make([]byte, length)
			_, err := dev.ReadAt(buf, from)
			if err != nil && err != io.EOF {
				binary.BigEndian.PutUint32(repHdr[4:8], uint32(unix.EIO))
				_, _ = conn.Write(repHdr[:])
				continue
			}
			binary.BigEndian.PutUint32(repHdr[4:8], 0)
			if _, err := conn.Write(repHdr[:]); err != nil {
				return
			}
			if _, err := conn.Write(buf); err != nil {
				return
			}
		case nbdCmdWrite:
			buf := make([]byte, length)
			if _, err := io.ReadFull(conn, buf); err != nil {
				return
			}
			_, err := dev.WriteAt(buf, from)
			if err != nil {
				binary.BigEndian.PutUint32(repHdr[4:8], uint32(unix.EIO))
			} else {
				binary.BigEndian.PutUint32(repHdr[4:8], 0)
			}
			if _, err := conn.Write(repHdr[:]); err != nil {
				return
			}
		case nbdCmdFlush:
			if err := dev.Sync(); err != nil {
				binary.BigEndian.PutUint32(repHdr[4:8], uint32(unix.EIO))
			} else {
				binary.BigEndian.PutUint32(repHdr[4:8], 0)
			}
			if _, err := conn.Write(repHdr[:]); err != nil {
				return
			}
		case nbdCmdTrim:
			binary.BigEndian.PutUint32(repHdr[4:8], 0)
			if _, err := conn.Write(repHdr[:]); err != nil {
				return
			}
		case nbdCmdDisc:
			return
		default:
			binary.BigEndian.PutUint32(repHdr[4:8], uint32(unix.EINVAL))
			if _, err := conn.Write(repHdr[:]); err != nil {
				return
			}
		}
	}
}
