//go:build windows

package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

// Список приложений для раздельного туннеля: все процессы с видимым exe-путём,
// без системных, с именем издателя из версионного ресурса.

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procSnapshot       = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcFirst      = kernel32.NewProc("Process32FirstW")
	procProcNext       = kernel32.NewProc("Process32NextW")
	procOpenProc       = kernel32.NewProc("OpenProcess")
	procQueryImageName = kernel32.NewProc("QueryFullProcessImageNameW")
	procCloseHandle    = kernel32.NewProc("CloseHandle")

	versionDLL   = syscall.NewLazyDLL("version.dll")
	procVerSize  = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procVerInfo  = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQuery = versionDLL.NewProc("VerQueryValueW")
)

const (
	th32csSnapProcess   = 0x00000002
	processQueryLimited = 0x1000
)

type processEntry32 struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	Threads         uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

func processImage(pid uint32) string {
	h, _, _ := procOpenProc.Call(processQueryLimited, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer procCloseHandle.Call(h)
	buf := make([]uint16, 512)
	size := uint32(len(buf))
	r, _, _ := procQueryImageName.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

func publisherOf(path string) string {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	size, _, _ := procVerSize.Call(uintptr(unsafe.Pointer(p)), 0)
	if size == 0 {
		return ""
	}
	buf := make([]byte, size)
	r, _, _ := procVerInfo.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(size), uintptr(unsafe.Pointer(&buf[0])))
	if r == 0 {
		return ""
	}

	var ptr unsafe.Pointer
	var n uint32
	q, _ := syscall.UTF16PtrFromString(`\VarFileInfo\Translation`)
	if r, _, _ := procVerQuery.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(q)),
		uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n))); r == 0 || n < 4 {
		return ""
	}
	tr := (*[2]uint16)(ptr)
	lang, cp := tr[0], tr[1]

	for _, key := range []string{"CompanyName", "FileDescription"} {
		sub := "\\StringFileInfo\\" + hex4(lang) + hex4(cp) + "\\" + key
		sp, _ := syscall.UTF16PtrFromString(sub)
		var vp unsafe.Pointer
		var vn uint32
		if r, _, _ := procVerQuery.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(sp)),
			uintptr(unsafe.Pointer(&vp)), uintptr(unsafe.Pointer(&vn))); r != 0 && vn > 0 && vp != nil {
			s := syscall.UTF16ToString(unsafe.Slice((*uint16)(vp), vn))
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func hex4(v uint16) string {
	const hex = "0123456789abcdef"
	return string([]byte{hex[(v>>12)&0xf], hex[(v>>8)&0xf], hex[(v>>4)&0xf], hex[v&0xf]})
}

func isSystemPath(low string) bool {
	sys := strings.ToLower(os.Getenv("SystemRoot"))
	return strings.HasPrefix(low, sys+`\`) ||
		strings.Contains(low, `\windowsapps\`) ||
		strings.HasSuffix(low, `\jbvpn.exe`)
}

// scanApps — объединённый список: установленные программы (реестр) и всё,
// что сейчас запущено. Раньше список строился только по запущенным процессам,
// поэтому в нём не было игр и программ «до запуска» — а выбрать их нужно
// заранее, иначе правило раздельного туннеля не сработает.
func scanApps() []AppItem {
	seen := map[string]*AppItem{}
	running := scanRunning()
	for _, it := range running {
		key := strings.ToLower(it.Path)
		cp := it
		cp.Running = true
		seen[key] = &cp
	}
	for _, it := range scanInstalled() {
		key := strings.ToLower(it.Path)
		if cur, ok := seen[key]; ok {
			// Уже есть как запущенное: добавляем издателя и число процессов.
			cur.Running = true
			if cur.Name == "" || len(cur.Name) > len(it.Name) {
				cur.Name = it.Name
			}
			if cur.Publisher == "" {
				cur.Publisher = it.Publisher
			}
			continue
		}
		cp := it
		seen[key] = &cp
	}

	out := make([]AppItem, 0, len(seen))
	for _, it := range seen {
		if it.Publisher == "" {
			it.Publisher = publisherOf(it.Path)
		}
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		// Сначала запущенные, затем по алфавиту.
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// scanRunning — процессы с доступным путём к exe.
func scanRunning() []AppItem {
	snap, _, _ := procSnapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == uintptr(0xFFFFFFFF) {
		return nil
	}
	defer procCloseHandle.Call(snap)

	seen := map[string]*AppItem{}
	var e processEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	r, _, _ := procProcFirst.Call(snap, uintptr(unsafe.Pointer(&e)))
	for r != 0 {
		path := processImage(e.ProcessID)
		if path != "" {
			low := strings.ToLower(path)
			if !isSystemPath(low) {
				if it, ok := seen[low]; ok {
					it.Procs++
				} else {
					name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
					seen[low] = &AppItem{Name: name, Path: path, Procs: 1}
				}
			}
		}
		e.Size = uint32(unsafe.Sizeof(e))
		r, _, _ = procProcNext.Call(snap, uintptr(unsafe.Pointer(&e)))
	}

	out := make([]AppItem, 0, len(seen))
	for _, it := range seen {
		out = append(out, *it)
	}
	return out
}

// scanInstalled читает список установленных программ из реестра: имена и
// иконки лежат в ветках Uninstall, а пути к exe — в DisplayIcon и App Paths.
func scanInstalled() []AppItem {
	seen := map[string]*AppItem{}
	add := func(raw, display string) {
		path := exeFromIcon(raw)
		if path == "" {
			return
		}
		low := strings.ToLower(path)
		if isSystemPath(low) || isNoise(low, display) {
			return
		}
		if _, err := os.Stat(path); err != nil {
			return
		}
		if _, ok := seen[low]; ok {
			return
		}
		name := strings.TrimSpace(display)
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		seen[low] = &AppItem{Name: name, Path: path}
	}

	for _, root := range []struct {
		key  registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall`},
	} {
		k, err := registry.OpenKey(root.key, root.path, registry.READ|registry.WOW64_64KEY)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		k.Close()
		if err != nil {
			continue
		}
		for _, sub := range names {
			sk, err := registry.OpenKey(root.key, root.path+`\`+sub, registry.READ|registry.WOW64_64KEY)
			if err != nil {
				continue
			}
			display, _, _ := sk.GetStringValue("DisplayName")
			icon, _, _ := sk.GetStringValue("DisplayIcon")
			installed, _, _ := sk.GetStringValue("InstallLocation")
			sysComp, _, _ := sk.GetIntegerValue("SystemComponent")
			sk.Close()
			if display == "" || sysComp == 1 {
				continue
			}
			add(icon, display)
			// Часть установщиков не пишет DisplayIcon — ищем exe рядом с
			// папкой установки по имени программы.
			if exeFromIcon(icon) == "" && installed != "" {
				if p := exeInDir(installed, display); p != "" {
					add(p, display)
				}
			}
		}
	}

	// App Paths: там лежат exe для программ, запускаемых по имени.
	for _, root := range []struct {
		key  registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\App Paths`},
		{registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\App Paths`},
	} {
		k, err := registry.OpenKey(root.key, root.path, registry.READ|registry.WOW64_64KEY)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		k.Close()
		if err != nil {
			continue
		}
		for _, sub := range names {
			sk, err := registry.OpenKey(root.key, root.path+`\`+sub, registry.READ|registry.WOW64_64KEY)
			if err != nil {
				continue
			}
			val, _, _ := sk.GetStringValue("")
			sk.Close()
			add(val, strings.TrimSuffix(sub, filepath.Ext(sub)))
		}
	}

	out := make([]AppItem, 0, len(seen))
	for _, it := range seen {
		it.Publisher = publisherOf(it.Path)
		out = append(out, *it)
	}
	return out
}

// exeFromIcon чистит значение DisplayIcon: кавычки, «,0», переменные среды.
func exeFromIcon(v string) string {
	v = strings.TrimSpace(v)
	v = strings.Trim(v, `"`)
	if i := strings.Index(v, `",`); i > 0 {
		v = v[:i]
	}
	if i := strings.LastIndex(v, ","); i > 0 && !strings.Contains(v[i:], `\`) {
		if _, err := os.Stat(v); err != nil {
			v = v[:i]
		}
	}
	v = os.ExpandEnv(strings.Trim(v, `"`))
	if !strings.HasSuffix(strings.ToLower(v), ".exe") {
		return ""
	}
	return v
}

// exeInDir ищет exe в папке установки, предпочитая файл, похожий на имя.
func exeInDir(dir, display string) string {
	dir = os.ExpandEnv(strings.Trim(dir, `"`))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	want := strings.ToLower(strings.TrimSpace(display))
	var first string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".exe") {
			continue
		}
		if isNoise(strings.ToLower(e.Name()), display) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		base := strings.ToLower(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		if base == want || strings.HasPrefix(want, base) || strings.HasPrefix(base, want) {
			return p
		}
		if first == "" {
			first = p
		}
	}
	return first
}

// isNoise отсекает деинсталляторы, апдейтеры и рантаймы.
func isNoise(lowPath, display string) bool {
	base := strings.ToLower(filepath.Base(lowPath))
	d := strings.ToLower(display)
	for _, bad := range []string{"unins", "setup", "install", "update", "updater", "vc_redist", "vcredist", "dotnet", "dxsetup", "crash", "report", "helper", "service"} {
		if strings.Contains(base, bad) && !strings.Contains(base, strings.ToLower(strings.TrimSpace(d))) {
			return true
		}
	}
	if d == "" {
		return true
	}
	return false
}
