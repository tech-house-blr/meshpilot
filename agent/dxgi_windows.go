package main

// Desktop Duplication (DXGI), called directly through COM. It hands over each monitor's picture from the graphics
// card only when it has changed, which is much cheaper than copying the whole desktop with GDI. GDI remains the
// fallback: duplication is refused on rotated monitors, some hybrid graphics setups and the secure desktop.

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	dxgi               = windows.NewLazySystemDLL("dxgi.dll")
	d3d11              = windows.NewLazySystemDLL("d3d11.dll")
	pCreateDXGIFactory = dxgi.NewProc("CreateDXGIFactory1")
	pD3D11CreateDevice = d3d11.NewProc("D3D11CreateDevice")

	iidFactory1  = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidOutput1   = windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83, Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidTexture2D = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

// Positions of the methods used in each interface's table.
const (
	comQueryInterface = 0
	comRelease        = 2

	factoryEnumAdapters1 = 12
	adapterEnumOutputs   = 7
	outputGetDesc        = 7
	output1Duplicate     = 22
	dupAcquireNextFrame  = 8
	dupReleaseFrame      = 14
	deviceCreateTexture  = 5
	contextMap           = 14
	contextUnmap         = 15
	contextCopyResource  = 47

	dxgiNotFound    = 0x887a0002
	dxgiWaitTimeout = 0x887a0027
)

type comObj struct{ vtbl *[64]uintptr }

// call runs method i and returns its HRESULT.
//
//go:uintptrescapes
func (o *comObj) call(i int, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(o.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return uint32(r)
}

func (o *comObj) release() {
	if o != nil {
		o.call(comRelease)
	}
}

func failed(what string, hr uint32) error {
	if int32(hr) >= 0 {
		return nil
	}
	return fmt.Errorf("%s: %#x", what, hr)
}

type outputDesc struct {
	name                     [32]uint16
	left, top, right, bottom int32
	attached                 int32
	rotation                 uint32
	monitor                  uintptr
}

type frameInfo struct {
	lastPresent, lastMouse int64
	accumulated            uint32
	coalesced, protected   int32
	pointerX, pointerY     int32
	pointerVisible         int32
	metadata, pointerShape uint32
}

type textureDesc struct {
	width, height, mips, array, format, samples, quality, usage, bind, cpu, misc uint32
}

type mappedResource struct {
	data     unsafe.Pointer
	rowPitch uint32
	depth    uint32
}

// monitorCopy duplicates one monitor.
type monitorCopy struct {
	device, context, dup, staging *comObj
	x, y, w, h                    int // its place in the desktop picture
}

type duplicator struct {
	x, y     int // the desktop's origin when this was made
	monitors []*monitorCopy
}

func (d *duplicator) close() {
	for _, m := range d.monitors {
		m.staging.release()
		m.dup.release()
		m.context.release()
		m.device.release()
	}
	d.monitors = nil
}

// newDuplicator duplicates every monitor of the desktop whose top left corner is at x,y and that is w by h. It fails
// unless it can take all of them.
func newDuplicator(x, y, w, h int) (*duplicator, error) {
	if err := pCreateDXGIFactory.Find(); err != nil {
		return nil, err
	}
	var factory *comObj
	r, _, _ := pCreateDXGIFactory.Call(uintptr(unsafe.Pointer(&iidFactory1)), uintptr(unsafe.Pointer(&factory)))
	if err := failed("CreateDXGIFactory1", uint32(r)); err != nil {
		return nil, err
	}
	defer factory.release()
	d := &duplicator{x: x, y: y}
	for a := 0; ; a++ {
		var adapter *comObj
		if hr := factory.call(factoryEnumAdapters1, uintptr(a), uintptr(unsafe.Pointer(&adapter))); hr == dxgiNotFound {
			break
		} else if err := failed("EnumAdapters1", hr); err != nil {
			d.close()
			return nil, err
		}
		err := d.addAdapter(adapter, x, y, w, h)
		adapter.release()
		if err != nil {
			d.close()
			return nil, err
		}
	}
	if len(d.monitors) == 0 {
		return nil, errors.New("no monitor to duplicate")
	}
	return d, nil
}

func (d *duplicator) addAdapter(adapter *comObj, x, y, w, h int) error {
	for i := 0; ; i++ {
		var output *comObj
		if hr := adapter.call(adapterEnumOutputs, uintptr(i), uintptr(unsafe.Pointer(&output))); hr == dxgiNotFound {
			return nil
		} else if err := failed("EnumOutputs", hr); err != nil {
			return err
		}
		m, err := duplicateOutput(adapter, output, x, y, w, h)
		output.release()
		if err != nil {
			return err
		}
		if m != nil {
			d.monitors = append(d.monitors, m)
		}
	}
}

func duplicateOutput(adapter, output *comObj, x, y, w, h int) (*monitorCopy, error) {
	var desc outputDesc
	if err := failed("GetDesc", output.call(outputGetDesc, uintptr(unsafe.Pointer(&desc)))); err != nil {
		return nil, err
	}
	if desc.attached == 0 {
		return nil, nil
	}
	if desc.rotation > 1 {
		return nil, errors.New("a monitor is rotated")
	}
	m := &monitorCopy{x: int(desc.left) - x, y: int(desc.top) - y, w: int(desc.right - desc.left), h: int(desc.bottom - desc.top)}
	if m.x < 0 || m.y < 0 || m.w < 1 || m.h < 1 || m.x+m.w > w || m.y+m.h > h {
		return nil, errors.New("a monitor lies outside the desktop")
	}
	ok := false
	defer func() {
		if !ok {
			(&duplicator{monitors: []*monitorCopy{m}}).close()
		}
	}()
	r, _, _ := pD3D11CreateDevice.Call(uintptr(unsafe.Pointer(adapter)), 0, 0, 0, 0, 0, 7, // unknown driver type, SDK 7
		uintptr(unsafe.Pointer(&m.device)), 0, uintptr(unsafe.Pointer(&m.context)))
	if err := failed("D3D11CreateDevice", uint32(r)); err != nil {
		return nil, err
	}
	var output1 *comObj
	if err := failed("IDXGIOutput1", output.call(comQueryInterface, uintptr(unsafe.Pointer(&iidOutput1)), uintptr(unsafe.Pointer(&output1)))); err != nil {
		return nil, err
	}
	defer output1.release()
	if err := failed("DuplicateOutput", output1.call(output1Duplicate, uintptr(unsafe.Pointer(m.device)), uintptr(unsafe.Pointer(&m.dup)))); err != nil {
		return nil, err
	}
	// A texture the processor can read: B8G8R8A8, staging, CPU read access.
	td := textureDesc{width: uint32(m.w), height: uint32(m.h), mips: 1, array: 1, format: 87, samples: 1, usage: 3, cpu: 0x20000}
	if err := failed("CreateTexture2D", m.device.call(deviceCreateTexture, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&m.staging)))); err != nil {
		return nil, err
	}
	ok = true
	return m, nil
}

// update copies what has changed since the last call into pix, a BGRX picture of the desktop stride pixels wide, and
// reports whether anything had.
func (d *duplicator) update(pix []byte, stride int) (changed bool, err error) {
	for _, m := range d.monitors {
		c, err := m.update(pix, stride)
		if err != nil {
			return false, err
		}
		changed = changed || c
	}
	return changed, nil
}

func (m *monitorCopy) update(pix []byte, stride int) (bool, error) {
	var info frameInfo
	var resource *comObj
	hr := m.dup.call(dupAcquireNextFrame, 0, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&resource)))
	if hr == dxgiWaitTimeout {
		return false, nil
	}
	if err := failed("AcquireNextFrame", hr); err != nil {
		return false, err
	}
	defer resource.release()
	if info.lastPresent == 0 { // only the pointer moved
		return false, failed("ReleaseFrame", m.dup.call(dupReleaseFrame))
	}
	var texture *comObj
	hr = resource.call(comQueryInterface, uintptr(unsafe.Pointer(&iidTexture2D)), uintptr(unsafe.Pointer(&texture)))
	if err := failed("ID3D11Texture2D", hr); err != nil {
		m.dup.call(dupReleaseFrame)
		return false, err
	}
	m.context.call(contextCopyResource, uintptr(unsafe.Pointer(m.staging)), uintptr(unsafe.Pointer(texture)))
	texture.release()
	if err := failed("ReleaseFrame", m.dup.call(dupReleaseFrame)); err != nil {
		return false, err
	}
	var mapped mappedResource
	hr = m.context.call(contextMap, uintptr(unsafe.Pointer(m.staging)), 0, 1, 0, uintptr(unsafe.Pointer(&mapped))) // for reading
	if err := failed("Map", hr); err != nil {
		return false, err
	}
	src := unsafe.Slice((*byte)(mapped.data), int(mapped.rowPitch)*m.h)
	for row := 0; row < m.h; row++ {
		copy(pix[((m.y+row)*stride+m.x)*4:][:m.w*4], src[row*int(mapped.rowPitch):])
	}
	m.context.call(contextUnmap, uintptr(unsafe.Pointer(m.staging)), 0)
	return true, nil
}
