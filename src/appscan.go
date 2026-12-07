package main

import (
	"encoding/binary"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

// ---------- поиск установленных программ ----------
//
// Окно раздельного туннеля умеет принимать список .exe вручную, но человеку
// проще выбрать из того, что уже стоит на компьютере. Собираем кандидатов из
// трёх источников, которые есть на любой Windows:
//   * ярлыки меню «Пуск» — самый точный путь: в ярлыке записан настоящий .exe;
//   * HKLM/HKCU ...\App Paths — так регистрируются исполняемые файлы программ;
//   * ключи Uninstall — там DisplayIcon/InstallLocation дают папку программы.
// Приложения Microsoft Store (UWP) отсекаются: у них нет собственного процесса,
// правило по имени процесса для них не сработает.

// installedApp — программа, которую можно показать в списке выбора.
type installedApp struct {
	Name string // название для человека
	Path string // полный путь к .exe
}

// scanInstalledApps собирает установленные программы, убирает дубли и мусор.
// Возвращает список, отсортированный по названию.
func scanInstalledApps() []installedApp {
	seen := map[string]int{} // путь в нижнем регистре -> индекс в out
	var out []installedApp

	add := func(name, path string) {
		path = cleanAppPath(path)
		if path == "" {
			return
		}
		if !looksLikeMainExe(path) {
			return
		}
		key := strings.ToLower(path)
		if i, ok := seen[key]; ok {
			// Уже есть: сохраняем более осмысленное название.
			if out[i].Name == "" || strings.EqualFold(out[i].Name, filepath.Base(out[i].Path)) {
				if name != "" {
					out[i].Name = name
				}
			}
			return
		}
		seen[key] = len(out)
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		out = append(out, installedApp{Name: name, Path: path})
	}

	// 1. Ярлыки меню «Пуск» (для всех пользователей и для текущего).
	for _, dir := range startMenuDirs() {
		filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			if !strings.EqualFold(filepath.Ext(p), ".lnk") {
				return nil
			}
			target := shortcutTarget(p)
			if target == "" {
				return nil
			}
			add(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), target)
			return nil
		})
	}

	// 2. App Paths — «канонический» адрес исполняемого файла программы.
	for _, root := range appPathRoots() {
		sub, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`, registry.READ)
		if err != nil {
			continue
		}
		names, _ := sub.ReadSubKeyNames(-1)
		sub.Close()
		for _, n := range names {
			k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+n, registry.READ)
			if err != nil {
				continue
			}
			val, _, err := k.GetStringValue("")
			k.Close()
			if err != nil {
				continue
			}
			add(strings.TrimSuffix(n, filepath.Ext(n)), val)
		}
	}

	// 3. Uninstall — берём DisplayIcon (там часто «C:\...\app.exe,0») или
	// InstallLocation, где ищем самый крупный .exe: он и есть программа.
	for _, root := range uninstallRoots() {
		for _, base := range uninstallKeys {
			sub, err := registry.OpenKey(root, base, registry.READ)
			if err != nil {
				continue
			}
			names, _ := sub.ReadSubKeyNames(-1)
			sub.Close()
			for _, n := range names {
				k, err := registry.OpenKey(root, base+`\`+n, registry.READ)
				if err != nil {
					continue
				}
				name, _, _ := k.GetStringValue("DisplayName")
				icon, _, _ := k.GetStringValue("DisplayIcon")
				loc, _, _ := k.GetStringValue("InstallLocation")
				k.Close()
				if name == "" {
					continue
				}
				if p := exeFromDisplayIcon(icon); p != "" {
					add(name, p)
					continue
				}
				if p := biggestExeIn(loc); p != "" {
					add(name, p)
				}
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

var uninstallKeys = []string{
	`SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`,
	`SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`,
}

// startMenuDirs — папки меню «Пуск» с ярлыками.
func startMenuDirs() []string {
	var dirs []string
	for _, env := range []string{"ProgramData", "APPDATA"} {
		base := os.Getenv(env)
		if base == "" {
			continue
		}
		dirs = append(dirs,
			filepath.Join(base, `Microsoft\Windows\Start Menu\Programs`))
	}
	return dirs
}

// appPathRoots / uninstallRoots — ветки реестра, которые смотрим и для 32-, и
// для 64-битных программ (на 32-битной Windows 64-битные ключи просто пусты).
func appPathRoots() []registry.Key {
	return []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER}
}

func uninstallRoots() []registry.Key {
	return []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER}
}

// cleanAppPath нормализует то, что пришло из реестра или ярлыка.
func cleanAppPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.Trim(p, `"`)
	// DisplayIcon часто пишется как «C:\...\app.exe,0» — отрезаем индекс.
	if i := strings.LastIndex(p, ","); i > 0 {
		tail := strings.TrimSpace(p[i+1:])
		if tail != "" && strings.Trim(tail, "0123456789-") == "" {
			p = strings.TrimSpace(p[:i])
		}
	}
	if !strings.EqualFold(filepath.Ext(p), ".exe") {
		return ""
	}
	if !filepath.IsAbs(p) {
		return ""
	}
	return filepath.Clean(p)
}

// looksLikeMainExe отбрасывает то, что никогда не бывает «приложением»:
// системные файлы, деинсталляторы, обновляторы, UWP и несуществующие пути.
func looksLikeMainExe(p string) bool {
	low := strings.ToLower(p)
	if strings.Contains(low, `\windows\`) || strings.Contains(low, `\windowsapps\`) {
		return false
	}
	if _, err := os.Stat(p); err != nil {
		return false
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(low), ".exe"))
	for _, bad := range []string{"unins", "uninst", "setup", "install", "update", "updater",
		"helper", "crashpad", "crashreport", "elevate", "vc_redist", "dxsetup", "vcredist"} {
		if strings.HasPrefix(base, bad) {
			return false
		}
	}
	return true
}

// exeFromDisplayIcon достаёт путь к .exe из значения DisplayIcon.
func exeFromDisplayIcon(v string) string {
	p := cleanAppPath(v)
	if p == "" {
		return ""
	}
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// biggestExeIn ищет в папке установки самый крупный .exe не глубже двух
// уровней: обычно это и есть исполняемый файл программы.
func biggestExeIn(dir string) string {
	dir = strings.Trim(strings.TrimSpace(dir), `"`)
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	var best string
	var bestSize int64 = -1
	depth := strings.Count(filepath.Clean(dir), string(filepath.Separator))
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.IsDir() {
			if strings.Count(filepath.Clean(p), string(filepath.Separator))-depth > 2 {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(p), ".exe") {
			return nil
		}
		if !looksLikeMainExe(p) {
			return nil
		}
		if info.Size() > bestSize {
			best, bestSize = p, info.Size()
		}
		return nil
	})
	return best
}

// ---------- чтение ярлыков .lnk (MS-SHLLINK) ----------
//
// Полноценный COM-разбор здесь не нужен: задача одна — достать путь к .exe.
// Берём секцию LinkInfo (LocalBasePath + CommonPathSuffix); если её нет или она
// в юникоде, ищем в файле строку вида «X:\...\что-то.exe».

func shortcutTarget(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 0x4C {
		return ""
	}
	if binary.LittleEndian.Uint32(data[0:4]) != 0x4C {
		return ""
	}
	flags := binary.LittleEndian.Uint32(data[20:24])

	if flags&0x2 != 0 { // HasLinkInfo
		off := 0x4C
		if flags&0x1 != 0 { // HasLinkTargetIDList — пропускаем список
			if off+2 <= len(data) {
				idLen := int(binary.LittleEndian.Uint16(data[off : off+2]))
				off += 2 + idLen
			}
		}
		if target := targetFromLinkInfo(data, off); target != "" {
			return target
		}
	}
	return scanExeString(data)
}

// targetFromLinkInfo разбирает структуру LinkInfo по смещению off.
func targetFromLinkInfo(data []byte, off int) string {
	if off+0x1C > len(data) {
		return ""
	}
	liSize := int(binary.LittleEndian.Uint32(data[off : off+4]))
	if liSize <= 0 || off+liSize > len(data) || liSize < 0x1C {
		return ""
	}
	li := data[off : off+liSize]
	liFlags := binary.LittleEndian.Uint32(li[8:12])
	baseOff := int(binary.LittleEndian.Uint32(li[16:20]))
	suffixOff := int(binary.LittleEndian.Uint32(li[24:28]))

	// Юникодные смещения идут после ANSI-полей 0x1C.
	baseOffU, suffixOffU := 0, 0
	if liSize >= 0x24 {
		baseOffU = int(binary.LittleEndian.Uint32(li[28:32]))
		suffixOffU = int(binary.LittleEndian.Uint32(li[32:36]))
	}

	join := func(base, suffix string) string {
		base = strings.TrimSpace(base)
		suffix = strings.TrimSpace(suffix)
		if base == "" {
			return ""
		}
		if suffix != "" {
			base = strings.TrimRight(base, `\`) + `\` + strings.TrimLeft(suffix, `\`)
		}
		return base
	}

	if liFlags&0x1 != 0 { // VolumeIDAndLocalBasePath
		base := cString(li, baseOff)
		suffix := cString(li, suffixOff)
		if p := join(base, suffix); strings.EqualFold(filepath.Ext(p), ".exe") {
			return p
		}
		// Юникодный вариант тех же полей — в новых ярлыках он точнее.
		baseU := utf16String(li, baseOffU)
		suffixU := utf16String(li, suffixOffU)
		if p := join(baseU, suffixU); strings.EqualFold(filepath.Ext(p), ".exe") {
			return p
		}
	}
	return ""
}

// cString читает ANSI-строку с нулём на конце.
func cString(b []byte, off int) string {
	if off <= 0 || off >= len(b) {
		return ""
	}
	end := off
	for end < len(b) && b[end] != 0 {
		end++
	}
	return string(b[off:end])
}

// utf16String читает UTF-16LE строку с нулём на конце.
func utf16String(b []byte, off int) string {
	if off <= 0 || off+1 >= len(b) {
		return ""
	}
	var units []uint16
	for i := off; i+1 < len(b); i += 2 {
		u := binary.LittleEndian.Uint16(b[i : i+2])
		if u == 0 {
			break
		}
		units = append(units, u)
		if len(units) > 1024 {
			break
		}
	}
	if len(units) == 0 {
		return ""
	}
	return string(utf16.Decode(units))
}

// scanExeString — запасной путь: ищем в файле ярлыка первую строку, похожую на
// путь к .exe (ANSI «C:\...» или UTF-16LE с тем же видом).
func scanExeString(data []byte) string {
	// ANSI
	for i := 0; i+4 < len(data); i++ {
		if !isDriveStart(data, i, 1) {
			continue
		}
		end := i
		for end < len(data) && data[end] != 0 && end-i < 520 {
			end++
		}
		cand := string(data[i:end])
		if strings.EqualFold(filepath.Ext(cand), ".exe") && !strings.Contains(cand, "..") {
			return cand
		}
	}
	// UTF-16LE
	for i := 0; i+8 < len(data); i += 2 {
		if !isDriveStart(data, i, 2) {
			continue
		}
		var units []uint16
		for j := i; j+1 < len(data); j += 2 {
			u := binary.LittleEndian.Uint16(data[j : j+2])
			if u == 0 || len(units) > 300 {
				break
			}
			units = append(units, u)
		}
		cand := string(utf16.Decode(units))
		if strings.EqualFold(filepath.Ext(cand), ".exe") && !strings.Contains(cand, "..") {
			return cand
		}
	}
	return ""
}

// isDriveStart проверяет «X:\» в позиции i с шагом step (1 — ANSI, 2 — UTF-16).
func isDriveStart(data []byte, i, step int) bool {
	if i+3*step >= len(data) {
		return false
	}
	c := data[i]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
		return false
	}
	if data[i+step] != ':' || data[i+2*step] != '\\' {
		return false
	}
	return true
}

// logAppsShort пишет в журнал, сколько программ нашлось: по нему видно, если
// сканирование почему-то вернуло пусто.
func logAppsShort(list []installedApp) {
	log.Printf("установленных программ найдено: %d", len(list))
}
