package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// printLogs печатает в консоль журнал самой программы: при «запускается
// и сразу закрывается» причина всегда в app.log или crash.log, но найти их
// и открыть блокнотом — лишний шаг для пользователя.
func printLogs(dir string, w io.Writer) {
	fmt.Fprintln(w, "\n=== ЖУРНАЛ ПРОГРАММЫ (JBVPN.exe) ===")

	cands := []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN", "app.log"),
		filepath.Join(dir, "app.log"),
		filepath.Join(os.TempDir(), "jbvpn-app.log"),
	}

	found := false
	for _, p := range cands {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		found = true
		fmt.Fprintf(w, "\n--- %s (%d байт, изменён %s) ---\n", p, st.Size(), st.ModTime().Format("2006-01-02 15:04:05"))
		if tail := tailFile(p, 60); tail != "" {
			fmt.Fprint(w, tail)
			if !strings.HasSuffix(tail, "\n") {
				fmt.Fprintln(w)
			}
		} else {
			fmt.Fprintln(w, "(файл пуст)")
		}
	}
	if !found {
		fmt.Fprintln(w, "app.log не найден ни в %LOCALAPPDATA%\\JBVPN, ни рядом с программой, ни в TEMP.")
		fmt.Fprintln(w, "Значит программа не успела даже начать запись журнала — её блокирует")
		fmt.Fprintln(w, "антивирус/политика или запускается другой файл.")
	}

	for _, p := range []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN", "crash.log"),
		filepath.Join(dir, "crash.log"),
	} {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		fmt.Fprintf(w, "\n--- %s (%d байт) — начало файла, важные строки, конец ---\n", p, st.Size())
		printCrash(p, w)
	}

	// Список файлов в папке данных: видно, создавались ли config.json,
	// session.json и прочее — то есть дошла ли программа до своей логики.
	dataDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "JBVPN")
	if ents, err := os.ReadDir(dataDir); err == nil {
		fmt.Fprintf(w, "\n--- содержимое %s ---\n", dataDir)
		for _, e := range ents {
			if info, ierr := e.Info(); ierr == nil {
				fmt.Fprintf(w, "%-28s %10d  %s\n", e.Name(), info.Size(), info.ModTime().Format("2006-01-02 15:04"))
			}
		}
	}
	fmt.Fprintln(w)
}

// tailFile возвращает последние n строк файла.
func tailFile(p string, n int) string {
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n") + "\n"
}

// printCrash печатает crash.log так, чтобы причина падения была видна сразу:
// начало файла (там строка вида «fatal error: …» и стек сбоя), затем все
// «важные» строки, затем конец. Раньше печатался только конец — и самое
// главное, ради чего лог пишется, обрезалось.
func printCrash(p string, w io.Writer) {
	data, err := os.ReadFile(p)
	if err != nil {
		fmt.Fprintf(w, "(не читается: %v)\n", err)
		return
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		fmt.Fprintln(w, "(файл пуст)")
		return
	}

	const headN, tailN = 40, 20
	// Если в файле несколько запусков, показываем последний блок: строка
	// «===== … запуск, поток ошибок подключён к этому файлу =====» ставится
	// перед дампом, значит причина ниже неё, а не в самом начале файла.
	start := 0
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "=====") {
			start = i
		}
	}
	if start > len(lines)-5 {
		start = 0
	}
	lines = lines[start:]
	fmt.Fprintf(w, "  [строк всего: %d, показываю с %d-й]\n", len(lines)+start, start+1)
	headEnd := headN
	if headEnd > len(lines) {
		headEnd = len(lines)
	}
	for i := 0; i < headEnd; i++ {
		fmt.Fprintln(w, "  "+lines[i])
	}

	// Ключевые строки ищем по всему файлу: они могут оказаться и в середине.
	keys := []string{"fatal error", "panic:", "panic ", "signal ", "Exception", "runtime stack",
		"unexpected signal", "0xc0000005", "stack overflow", "out of memory",
		"=====", "окно закрылось само", "panic in "}
	var important []string
	for _, l := range lines[headEnd:] {
		low := strings.ToLower(l)
		for _, k := range keys {
			if strings.Contains(low, strings.ToLower(k)) {
				important = append(important, l)
				break
			}
		}
	}
	if len(important) > 0 {
		fmt.Fprintln(w, "  … [важные строки из остальной части файла] …")
		if len(important) > 25 {
			important = important[len(important)-25:]
		}
		for _, l := range important {
			fmt.Fprintln(w, "  "+l)
		}
	}

	if len(lines) > headEnd {
		from := len(lines) - tailN
		if from < headEnd {
			from = headEnd
		}
		fmt.Fprintln(w, "  … [конец файла] …")
		for _, l := range lines[from:] {
			fmt.Fprintln(w, "  "+l)
		}
	}
	fmt.Fprintln(w)
}
