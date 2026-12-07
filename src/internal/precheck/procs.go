package precheck

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// enumerateCopies — перечисление процессов JBVPN.exe напрямую через Win32
// (Toolhelp32 + QueryFullProcessImageName).
//
// Раньше список получали вызовом PowerShell (`Get-Process JBVPN | …`). Если
// PowerShell не стартовал (политика выполнения, урезанный PATH, антивирус,
// отсутствие нужного компонента), функция молча возвращала пустой список —
// и проверка «уже запущенный JBVPN» делала вывод «процесса нет», хотя
// программа спокойно работала в трее: мьютекс единственного экземпляра
// держал живой процесс. Пользователь получал бесполезный совет «закройте
// JBVPN.exe в диспетчере задач», где процесса как раз и не было.
//
// Прямой вызов Win32 не зависит от PowerShell и кодировки консоли.
func enumerateCopies() ([]procCopy, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	if err := windows.Process32First(snap, &e); err != nil {
		return nil, err
	}
	res := make([]procCopy, 0, 2)
	for {
		name := windows.UTF16ToString(e.ExeFile[:])
		if strings.EqualFold(name, "JBVPN.exe") {
			res = append(res, procCopy{pid: int(e.ProcessID), path: processPath(e.ProcessID)})
		}
		if err := windows.Process32Next(snap, &e); err != nil {
			break
		}
	}
	return res, nil
}

// processPath — полный путь к образу процесса. Пустая строка, если путь
// недоступен (чужой сеанс, защищённый процесс): такой процесс затем считается
// «нашей» копией, чтобы не пугать пользователя ложным «другая папка».
func processPath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// NoRunningCopies — «копий JBVPN в системе нет» и «это удалось выяснить».
// Второе значение false, если перечислить процессы не получилось: тогда
// нельзя утверждать ни то, что программа запущена, ни то, что она закрыта.
func NoRunningCopies() (none, known bool) {
	copies, err := enumerateCopies()
	if err != nil {
		return false, false
	}
	return len(copies) == 0, true
}
