package alarmled

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The kernel's GPIO character device, version 2 of its interface
// (include/uapi/linux/gpio.h). On a Pi 4, gpiochip0 is the 40-pin header.
const (
	chipPath = "/dev/gpiochip0"

	getLineIoctl       = 0xC250B407 // GPIO_V2_GET_LINE_IOCTL
	lineSetValuesIoctl = 0xC010B40F // GPIO_V2_LINE_SET_VALUES_IOCTL
	lineFlagOutput     = 1 << 3     // GPIO_V2_LINE_FLAG_OUTPUT
)

type lineConfig struct {
	flags    uint64
	numAttrs uint32
	_        [5]uint32
	_        [10][3]uint64 // attributes, unused
}

type lineRequest struct {
	offsets         [64]uint32
	consumer        [32]byte
	config          lineConfig
	numLines        uint32
	eventBufferSize uint32
	_               [5]uint32
	fd              int32
}

type lineValues struct{ bits, mask uint64 }

// Pin is one GPIO line, held as an output until Close.
type Pin struct{ fd int }

// OpenPin takes the line by its GPIO number (17 is pin 11 of the header); it
// starts low. The kernel refuses a line another program holds.
func OpenPin(gpio int) (*Pin, error) {
	chip, err := os.OpenFile(chipPath, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer chip.Close()
	req := lineRequest{numLines: 1, config: lineConfig{flags: lineFlagOutput}}
	req.offsets[0] = uint32(gpio)
	copy(req.consumer[:], "smarthome alarm")
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, chip.Fd(), getLineIoctl, uintptr(unsafe.Pointer(&req))); errno != 0 {
		return nil, fmt.Errorf("GPIO%d: %w", gpio, errno)
	}
	unix.CloseOnExec(int(req.fd))
	return &Pin{fd: int(req.fd)}, nil
}

func (p *Pin) Set(on bool) error {
	v := lineValues{mask: 1}
	if on {
		v.bits = 1
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(p.fd), lineSetValuesIoctl, uintptr(unsafe.Pointer(&v))); errno != 0 {
		return errno
	}
	return nil
}

func (p *Pin) Close() error { return unix.Close(p.fd) }
