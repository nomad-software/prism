package stats

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Linux reads the statistics from the files Linux keeps in /proc and /sys,
// under Root, which is "/" but for tests.
type Linux struct {
	Root string
}

// CPU reads /proc/stat.
func (l Linux) CPU() (CPU, error) {
	f, err := os.Open(filepath.Join(l.Root, "proc", "stat"))
	if err != nil {
		return CPU{}, err
	}
	defer f.Close()
	return parseStat(f)
}

// Memory reads /proc/meminfo.
func (l Linux) Memory() (Memory, error) {
	f, err := os.Open(filepath.Join(l.Root, "proc", "meminfo"))
	if err != nil {
		return Memory{}, err
	}
	defer f.Close()
	return parseMeminfo(f)
}

// Network reads the counters of each adapter. It reads /proc/net/dev in one
// call when it is there, which asks each driver for its counters once instead
// of once per file in sysfs, and falls back to /sys/class/net/*/statistics
// otherwise. Each adapter in /sys/class/net is a link to its device, and those
// the system made up are kept apart from the computer's own, under
// /sys/devices/virtual.
func (l Linux) Network() (map[string]NetCounters, error) {
	classDir := filepath.Join(l.Root, "sys", "class", "net")
	if counters, err := l.networkFromProc(classDir); err == nil {
		return counters, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return l.networkFromSys(classDir)
}

// networkFromProc reads all adapters' byte counters from /proc/net/dev in one
// read and checks each adapter's /sys/class/net link for Virtual.
func (l Linux) networkFromProc(classDir string) (map[string]NetCounters, error) {
	f, err := os.Open(filepath.Join(l.Root, "proc", "net", "dev"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	counters, err := parseProcNetDev(f)
	if err != nil {
		return nil, err
	}
	for name, c := range counters {
		device, _ := os.Readlink(classDir + "/" + name)
		c.Virtual = strings.Contains(filepath.ToSlash(device), "/devices/virtual/")
		counters[name] = c
	}
	return counters, nil
}

// parseProcNetDev reads the received and sent bytes of each adapter from
// /proc/net/dev: two header lines, then "<name>: rx_bytes ... tx_bytes ...".
// rx_bytes is the 1st field after the colon and tx_bytes is the 9th.
func parseProcNetDev(r io.Reader) (map[string]NetCounters, error) {
	counters := map[string]NetCounters{}
	s := bufio.NewScanner(r)
	for s.Scan() {
		line := s.Bytes()
		nameBytes, rest, ok := bytes.Cut(line, []byte{':'})
		if !ok {
			continue
		}
		name := string(bytes.TrimSpace(nameBytes))
		if name == "" {
			continue
		}
		rxField, rest := nextField(rest)
		if len(rxField) == 0 {
			continue
		}
		rx, err := parseUintBytes(rxField)
		if err != nil {
			continue
		}
		// Skip the 7 remaining receive fields to reach tx_bytes (index 8).
		for range 7 {
			_, rest = nextField(rest)
		}
		txField, _ := nextField(rest)
		if len(txField) == 0 {
			continue
		}
		tx, err := parseUintBytes(txField)
		if err != nil {
			continue
		}
		counters[name] = NetCounters{Received: rx, Sent: tx}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return counters, nil
}

// networkFromSys reads the counters of each adapter in /sys/class/net. An
// adapter whose counters cannot be read, as one that went away while they
// were being read, is left out.
func (l Linux) networkFromSys(dir string) (map[string]NetCounters, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	var buf [64]byte
	counters := make(map[string]NetCounters, len(names))
	for _, name := range names {
		statistics := dir + "/" + name + "/statistics"
		received, err := readCounter(statistics+"/rx_bytes", buf[:])
		if err != nil {
			continue
		}
		sent, err := readCounter(statistics+"/tx_bytes", buf[:])
		if err != nil {
			continue
		}
		device, _ := os.Readlink(dir + "/" + name)
		counters[name] = NetCounters{
			Received: received,
			Sent:     sent,
			Virtual:  strings.Contains(filepath.ToSlash(device), "/devices/virtual/"),
		}
	}
	return counters, nil
}

// userHZ is how many ticks a second the times of processes in /proc are
// counted in: USER_HZ, which Linux keeps at 100 for every program, whatever
// its own clock runs at.
const userHZ = 100

// Processes reads /proc/<pid>/stat of every process (which holds its name,
// parent, flags, CPU ticks, start time and resident pages, and whose inode
// owner is the user it runs for), and /proc/<pid>/cmdline of a non-kernel
// process whose name the kernel cut short. A process that cannot be read, as
// one that ended while the others were being read, is left out.
func (l Linux) Processes() ([]Process, error) {
	dir := filepath.Join(l.Root, "proc")
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	procFD := int(f.Fd())
	page := uint64(os.Getpagesize())
	processes := make([]Process, 0, len(names))
	// Every file is read into the one buffer, which holds the whole of any
	// but a long cmdline, of which the start is all that is wanted.
	buf := make([]byte, 4096)
	for _, name := range names {
		pid, ok := parsePID(name)
		if !ok {
			continue
		}
		if p, err := readProcess(procFD, name, buf); err == nil {
			p.PID, p.Memory = pid, p.Memory*page
			processes = append(processes, p)
		}
	}
	return processes, nil
}

// parsePID parses a positive decimal process ID without allocating on
// non-numeric /proc entries.
func parsePID(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	n := 0
	for i := range len(s) {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n > 0
}

// readProcess reads the process whose folder under procFD is named pidName,
// all but its PID, with its memory in pages, using buf to read its files into.
func readProcess(procFD int, pidName string, buf []byte) (Process, error) {
	data, uid, err := readStatAt(procFD, pidName+"/stat", buf)
	if err != nil {
		return Process{}, err
	}
	p, err := parseProcessStat(data)
	if err != nil {
		return Process{}, err
	}
	p.UID = uid
	if len(p.Name) == commLength && !p.Kernel {
		if data, err := readIntoAt(procFD, pidName+"/cmdline", buf); err == nil {
			p.Name = fullName(p.Name, data)
		}
	}
	return p, nil
}

// readStatAt reads a /proc/<pid>/stat file relative to dirFD into buf and
// returns its bytes and the owner UID from fstat on the same descriptor. Since
// /proc/<pid>/stat is a single newline-terminated record, it stops as soon as
// the trailing newline is read, avoiding a second EOF read syscall.
func readStatAt(dirFD int, path string, buf []byte) ([]byte, int, error) {
	fd, err := openAt(dirFD, path)
	if err != nil {
		return nil, 0, err
	}
	defer syscall.Close(fd)
	var owner syscall.Stat_t
	if err := syscall.Fstat(fd, &owner); err != nil {
		return nil, 0, err
	}
	data, err := readFD(fd, buf, true)
	if err != nil {
		return nil, 0, err
	}
	return data, int(owner.Uid), nil
}

// readIntoAt reads the file at path relative to dirFD into buf, and returns
// what was read: all of the file, or as much as buf holds.
func readIntoAt(dirFD int, path string, buf []byte) ([]byte, error) {
	fd, err := openAt(dirFD, path)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	return readFD(fd, buf, false)
}

// readFD reads from fd into buf until EOF, buf is full, or (when stopAtNewline
// is set) a trailing newline is seen.
func readFD(fd int, buf []byte, stopAtNewline bool) ([]byte, error) {
	n := 0
	for n < len(buf) {
		m, err := syscall.Read(fd, buf[n:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m == 0 {
			break
		}
		n += m
		if stopAtNewline && buf[n-1] == '\n' {
			break
		}
	}
	return buf[:n], nil
}

// openAt opens path relative to dirFD for reading, retrying on EINTR.
func openAt(dirFD int, path string) (int, error) {
	for {
		fd, err := syscall.Openat(dirFD, path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err == nil {
			return fd, nil
		}
		if err != syscall.EINTR {
			return 0, err
		}
	}
}

// Signal sends the signal to the process, if /proc/<pid>/stat says it
// started when it did.
func (l Linux) Signal(p Process, number int) error {
	return signal(p, func(pid int) (uint64, bool) {
		data, err := os.ReadFile(filepath.Join(l.Root, "proc", fmt.Sprintf("%d", pid), "stat"))
		if err != nil {
			return 0, false
		}
		now, err := parseProcessStat(data)
		return now.Start, err == nil
	}, number)
}

// pfKthread is the flag of a process in /proc/<pid>/stat that says it is a
// thread of the kernel, PF_KTHREAD.
const pfKthread = 0x00200000

// parseProcessStat reads the name, times, start and resident pages of a
// process from its /proc/<pid>/stat: "1234 (name) S 1 ...", the PID of its
// parent, and whether it is a thread of the kernel. The name is in brackets,
// and can have spaces and brackets of its own, so the fields are those after
// the last closing bracket. Of them, ppid is the 2nd, flags the 7th, utime
// and stime the 12th and 13th, starttime the 20th, and rss (resident pages)
// the 22nd.
func parseProcessStat(data []byte) (Process, error) {
	left, right := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if left < 0 || right < left {
		return Process{}, errors.New("stat: no name")
	}
	// The fields are read as they are passed, without a string made of the
	// line or of each of them.
	var ppid, flags, utime, stime, starttime, rss uint64
	rest := data[right+1:]
	for _, value := range [...]*uint64{1: &ppid, 6: &flags, 11: &utime, 12: &stime, 19: &starttime, 21: &rss} {
		var field []byte
		if field, rest = nextField(rest); len(field) == 0 {
			return Process{}, errors.New("stat: too few fields")
		}
		if value == nil {
			continue
		}
		v, err := parseUintBytes(field)
		if err != nil {
			return Process{}, fmt.Errorf("stat: %w", err)
		}
		*value = v
	}
	return Process{
		Name:   string(data[left+1 : right]),
		CPU:    time.Duration(utime+stime) * (time.Second / userHZ),
		Start:  starttime,
		Memory: rss,
		Kernel: flags&pfKthread != 0,
		PPID:   int(ppid),
	}, nil
}

// parseUintBytes parses an unsigned base-10 integer from b without allocating.
func parseUintBytes(b []byte) (uint64, error) {
	if len(b) == 0 {
		return 0, errors.New("empty number")
	}
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid number %q", b)
		}
		d := uint64(c - '0')
		if n > (1<<64-1-d)/10 {
			return 0, fmt.Errorf("number overflow %q", b)
		}
		n = n*10 + d
	}
	return n, nil
}

// nextField returns the first of the fields of data, which spaces, tabs and
// new lines are between, and what follows it. The field is empty if there is
// none.
func nextField(data []byte) (field, rest []byte) {
	i := 0
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	j := i
	for j < len(data) && data[j] != ' ' && data[j] != '\t' && data[j] != '\n' && data[j] != '\r' {
		j++
	}
	return data[i:j], data[j:]
}

// commLength is the longest name the kernel keeps of a process, in
// /proc/<pid>/stat: TASK_COMM_LEN, 16, less its closing NUL. A longer one is
// cut short to it.
const commLength = 15

// fullName returns the whole name of a process whose name the kernel cut
// short, from its /proc/<pid>/cmdline: the file name of the program it ran,
// its first argument, if that starts with the name the kernel kept. A program
// that rewrote its arguments into one line has its name taken from before the
// first space, if its path has none ("/opt/app/app --type=x /a/b"), and after
// a status of its own is cut off ("sshd: user [priv]"), less a colon at its
// end. If the first argument does not start with the name kept, as of a
// thread of the kernel, which has none, or a program that renamed itself, the
// name kept is returned.
func fullName(name string, cmdline []byte) string {
	first, _, _ := bytes.Cut(cmdline, []byte{0})
	full := filepath.Base(string(first))
	if !strings.HasPrefix(full, name) {
		program, _, _ := strings.Cut(string(first), " ")
		if full = filepath.Base(program); !strings.HasPrefix(full, name) {
			return name
		}
	}
	rest := full[len(name):]
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = rest[:i]
	}
	return name + strings.TrimSuffix(rest, ":")
}

// readCounter reads a file that holds a single number into buf.
func readCounter(path string, buf []byte) (uint64, error) {
	data, err := readIntoAt(atFDCWD, path, buf)
	if err != nil {
		return 0, err
	}
	return parseUintBytes(bytes.TrimSpace(data))
}

// atFDCWD is AT_FDCWD for openat on an absolute or working-directory path.
const atFDCWD = -100

// parseStat reads the lines of /proc/stat about the processors: "cpu", which
// is all of them, and "cpu0", "cpu1" and so on. Their columns are user, nice,
// system, idle, iowait, irq, softirq, steal, guest and guest_nice; older
// kernels have fewer. Guest time is counted in user time already, so it is
// left out. It stops as soon as the processor lines end, without scanning the
// long intr line that follows them.
func parseStat(r io.Reader) (CPU, error) {
	var c CPU
	found := false
	br := bufio.NewReaderSize(r, 4096)
	for {
		line, err := br.ReadSlice('\n')
		if err != nil && err != io.EOF {
			if errors.Is(err, bufio.ErrBufferFull) && found && !bytes.HasPrefix(line, []byte("cpu")) {
				break
			}
			return CPU{}, err
		}
		if len(line) == 0 && err == io.EOF {
			break
		}
		if found && !bytes.HasPrefix(line, []byte("cpu")) {
			break
		}
		name, rest := nextField(line)
		if !bytes.HasPrefix(name, []byte("cpu")) {
			if err == io.EOF {
				break
			}
			continue
		}
		var ticks [8]uint64
		cols := 0
		for cols < len(ticks) {
			var field []byte
			if field, rest = nextField(rest); len(field) == 0 {
				break
			}
			n, perr := parseUintBytes(field)
			if perr != nil {
				return CPU{}, fmt.Errorf("/proc/stat: %s: %w", name, perr)
			}
			ticks[cols] = n
			cols++
		}
		if cols < 4 {
			if err == io.EOF {
				break
			}
			continue
		}
		const idle, iowait = 3, 4
		var t CPUTimes
		for i, n := range ticks {
			if i == idle || i == iowait {
				t.Idle += n
			} else {
				t.Busy += n
			}
		}
		if len(name) == len("cpu") {
			c.All, found = t, true
		} else if n, perr := parseUintBytes(name[len("cpu"):]); perr == nil {
			idx := int(n)
			// A processor that is offline has no line, so a gap in the
			// numbers is left as one that has spent no time.
			for len(c.Cores) <= idx {
				c.Cores = append(c.Cores, CPUTimes{})
			}
			c.Cores[idx] = t
		}
		if err == io.EOF {
			break
		}
	}
	if !found {
		return CPU{}, errors.New("/proc/stat: no line for the processors")
	}
	return c, nil
}

// parseMeminfo reads /proc/meminfo, whose values are in kibibytes. Memory in
// use is what is not available to be given to programs, which leaves out
// caches that can be dropped. Kernels older than 3.14 do not say what is
// available, and it is reckoned from what is free and cached there.
func parseMeminfo(r io.Reader) (Memory, error) {
	var total, available, memFree, buffers, cached, swapTotal, swapFree uint64
	var hasTotal, hasAvailable, hasSwapTotal, hasSwapFree bool
	s := bufio.NewScanner(r)
	for s.Scan() {
		name, rest, ok := bytes.Cut(s.Bytes(), []byte{':'})
		if !ok {
			continue
		}
		var target *uint64
		var seen *bool
		switch string(name) {
		case "MemTotal":
			target, seen = &total, &hasTotal
		case "MemAvailable":
			target, seen = &available, &hasAvailable
		case "MemFree":
			target = &memFree
		case "Buffers":
			target = &buffers
		case "Cached":
			target = &cached
		case "SwapTotal":
			target, seen = &swapTotal, &hasSwapTotal
		case "SwapFree":
			target, seen = &swapFree, &hasSwapFree
		default:
			continue
		}
		field, _ := nextField(rest)
		if len(field) == 0 {
			continue
		}
		n, err := parseUintBytes(field)
		if err != nil {
			continue
		}
		*target = n * 1024
		if seen != nil {
			*seen = true
		}
		if hasTotal && hasAvailable && hasSwapTotal && hasSwapFree {
			break
		}
	}
	if err := s.Err(); err != nil {
		return Memory{}, err
	}
	if !hasTotal {
		return Memory{}, errors.New("/proc/meminfo: no MemTotal")
	}
	if !hasAvailable {
		available = memFree + buffers + cached
	}
	m := Memory{
		Total:     total,
		Used:      total - min(available, total),
		SwapTotal: swapTotal,
	}
	m.SwapUsed = m.SwapTotal - min(swapFree, m.SwapTotal)
	return m, nil
}
