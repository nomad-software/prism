package ui

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/nomad-software/qute/qtcore"
	"github.com/nomad-software/qute/qtgui"
	"github.com/nomad-software/qute/qtwidgets"

	"github.com/nomad-software/prism/internal/chart"
	"github.com/nomad-software/prism/internal/settings"
	"github.com/nomad-software/prism/internal/stats"
	"github.com/nomad-software/prism/internal/usage"
)

// The columns of the processes.
const (
	colProcessPID = iota
	colProcessName
	colProcessCPU
	colProcessCores
	colProcessMemory
	processColumns
)

// processHeadings are the headings of the columns of the processes.
var processHeadings = [processColumns]string{"PID", "Name", "CPU", "Cores Used", "Memory"}

// processSorts are the settings' names of the columns of the processes, which
// they are sorted by.
var processSorts = [processColumns]string{
	colProcessPID:    settings.SortPID,
	colProcessName:   settings.SortName,
	colProcessCPU:    settings.SortCPU,
	colProcessCores:  settings.SortCores,
	colProcessMemory: settings.SortMemory,
}

// processShares are the shares of the width of the tree of processes, beside
// the PID, each other column has: the name two fifths, and the others a
// fifth.
var processShares = [processColumns]int{colProcessName: 2, colProcessCPU: 1, colProcessCores: 1, colProcessMemory: 1}

// columnPadding is the room either side of the PIDs, and sortArrowRoom that
// of the arrow beside the heading the tree is sorted by.
const (
	columnPadding = 24
	sortArrowRoom = 20
)

// processes is the tab of the processes: a tree of them, which can be sorted
// by any column, shown as a list or as a tree whose branches fold, of every
// process, those of people or the system's, and what sends the one chosen a
// signal.
type processes struct {
	section
	usage usage.Processes
	// list is every process read, and shown those the tree lists, in its
	// order from the top, each before those it started.
	list  []usage.Process
	shown []usage.Process
	tree  *processTree
	// rows are the rows of the tree, by their processes, and byItem by the
	// addresses of their items, as Qt names the one folded or chosen. tops
	// are those at the top of the tree, in order.
	rows   map[stats.ProcessKey]*processRow
	byItem map[unsafe.Pointer]*processRow
	tops   []*processRow
	// folded are the processes whose branches are folded; the others are
	// open, as each is at first.
	folded map[stats.ProcessKey]bool
	// search narrows the processes shown to those whose names or PIDs hold
	// what is written in it.
	search *qtwidgets.QLineEdit
	// filter chooses which processes are shown, and view whether as a list
	// or a tree.
	filter *qtwidgets.QComboBox
	view   iconChoice
	// signals lists stats.Signals, by their names, and send sends the one
	// chosen to the process chosen.
	signals *qtwidgets.QComboBox
	send    *qtwidgets.QPushButton
	// chosen is the process chosen in the tree, which is kept chosen as
	// the tree is sorted and read again, while it runs.
	chosen *stats.Process
	// filling says that the tree is being filled, while which what Qt says
	// is chosen, folded or open is not what the user chose.
	filling bool
	// lastHeaderWidth and lastPIDDigits record the header width and max PID
	// digit count fitColumns last sized for, so unchanged refreshes skip it.
	lastHeaderWidth, lastPIDDigits int
}

// processRow is a row of the tree: a process and the item that shows it,
// which is kept for as long as the process is listed, and moved, not made
// again, when the process is to be somewhere else in the tree.
type processRow struct {
	item *qtwidgets.QTreeWidgetItem
	proc stats.Process
	// cells are the texts the item shows, each of which is only written
	// again where it has changed.
	cells [processColumns]string
	// lastMeasured, lastBusy and lastDecimal keep the raw inputs formatted
	// into cells that are not already on proc, so an unchanged process skips
	// string formatting altogether.
	lastMeasured bool
	lastBusy     float64
	lastDecimal  bool
	// parent is the row it is under in the tree, or nil at the top or out
	// of the tree, children the rows under it, in order, and placed says
	// that it is in the tree.
	parent   *processRow
	children []*processRow
	placed   bool
	// above and below are the row it is to be under, and the rows to be
	// under it, as the tree is being put in order.
	above *processRow
	below []*processRow
	// open says that its branch is open in the tree, and unsure that what
	// the tree has it as is not known, as of a row just made or moved,
	// whose item the tree has forgotten.
	open, unsure bool
}

// makeProcesses makes the tab of the processes, sorted, chosen and shown as
// they last were.
func (w *Window) makeProcesses() {
	p := &w.processes
	p.section = newSection("Processes")
	// Which processes are shown, and how, are chosen below the tree, at its
	// left, and kept in the settings.
	p.filter = qtwidgets.NewQComboBox(nil)
	addItem(p.filter, "All", settings.ProcessesAll)
	addItem(p.filter, "User", settings.ProcessesUser)
	addItem(p.filter, "System", settings.ProcessesSystem)
	selectData(p.filter, w.config.ProcessFilter)
	p.view = newIconChoice(p.QWidget, []iconOption{
		{"List", settings.ViewList, drawProcessesIcon},
		{"Tree", settings.ViewTree, drawTreeIcon},
	})
	p.view.choose(w.config.ProcessView)
	p.filter.OnCurrentIndexChanged(func(int) { w.processViewChanged() })
	p.view.onChanged(w.processViewChanged)

	// What is searched for is written above the tree, and narrows it as it
	// is written. It is not kept.
	p.search = qtwidgets.NewQLineEdit(nil)
	p.search.SetPlaceholderText("Search by name or PID")
	p.search.SetClearButtonEnabled(true)
	p.search.OnTextChanged(func(string) { w.showProcesses() })
	p.layout.AddWidget(p.search)

	w.makeProcessTree()
	p.layout.AddWidgetFull(p.tree, 1, 0)
	p.layout.AddLayout(w.processControls())
}

// makeProcessTree makes the tree of the processes, sorted as they last were.
func (w *Window) makeProcessTree() {
	p := &w.processes
	p.folded = map[stats.ProcessKey]bool{}
	p.rows = map[stats.ProcessKey]*processRow{}
	p.byItem = map[unsafe.Pointer]*processRow{}
	p.tree = &processTree{
		resized: p.fitColumns,
		fontChanged: func() {
			p.lastHeaderWidth, p.lastPIDDigits = 0, 0
			p.fitColumns()
		},
	}
	qtwidgets.NewQTreeWidgetWith(p.tree, p.QWidget)
	p.tree.SetColumnCount(processColumns)
	p.tree.SetSelectionMode(qtwidgets.QAbstractItemViewSingleSelection)
	p.tree.SetUniformRowHeights(true)
	p.tree.SetAllColumnsShowFocus(true)
	// The branches are drawn beside the names, though the PIDs are first.
	p.tree.SetTreePosition(colProcessName)
	headings := p.tree.HeaderItem()
	for col, heading := range processHeadings {
		headings.SetText(col, heading)
		headings.SetTextAlignment(col, processAlignment(col))
		if col != colProcessName {
			// A column of numbers is sorted from the largest when it is
			// first chosen, and one of names from A.
			order := qtcore.NewQVariantOf(int(qtcore.DescendingOrder))
			headings.SetData(col, int(qtcore.InitialSortOrderRole), order)
			order.Delete()
		}
	}
	header := p.tree.Header()
	// The columns share the width of the tree, as fitColumns says, as it
	// grows and shrinks. They are not sized to what they hold, as Qt
	// would measure every row whenever any of them changed. The last has
	// what is left, so that they always fill the width.
	for col := range processColumns {
		header.SetSectionResizeMode(col, qtwidgets.QHeaderViewFixed)
	}
	header.SetStretchLastSection(true)
	// The tree is sorted here, not by Qt, so that the numbers are sorted
	// as numbers, the process chosen stays chosen, and those each process
	// started stay under it. It is sorted as the settings say, and how it
	// is sorted by clicking a heading is saved.
	header.SetSectionsClickable(true)
	header.SetSortIndicatorShown(true)
	w.applyProcessOrder()
	header.OnSortIndicatorChanged(w.processOrderChanged)
	p.tree.OnItemSelectionChanged(w.chooseProcess)
	p.tree.OnItemCollapsed(func(item *qtwidgets.QTreeWidgetItem) { p.fold(item, true) })
	p.tree.OnItemExpanded(func(item *qtwidgets.QTreeWidgetItem) { p.fold(item, false) })
}

// processTree is the tree of the processes, which fits its columns to its
// width as it is resized.
type processTree struct {
	qtwidgets.QTreeWidgetBase
	// resized is called once it has been resized.
	resized func()
	// fontChanged is called when the font or style changes.
	fontChanged func()
}

// ResizeEvent fits the columns to the width the tree has been given.
func (t *processTree) ResizeEvent(event *qtgui.QResizeEvent) {
	t.Super().ResizeEvent(event)
	if t.resized != nil {
		t.resized()
	}
}

// ChangeEvent invalidates cached column widths when the font or style changes.
func (t *processTree) ChangeEvent(event *qtcore.QEvent) {
	t.Super().ChangeEvent(event)
	switch event.Type() {
	case qtcore.QEventFontChange, qtcore.QEventApplicationFontChange, qtcore.QEventStyleChange:
		if t.fontChanged != nil {
			t.fontChanged()
		}
	}
}

// processControls returns the row below the tree: at its left which processes
// are shown and how, and at its right what sends the one chosen a signal.
func (w *Window) processControls() *qtwidgets.QHBoxLayout {
	p := &w.processes
	p.signals = qtwidgets.NewQComboBox(nil)
	for _, s := range stats.Signals() {
		p.signals.AddItem(fmt.Sprintf("%s (%d)", s.Name, s.Number))
	}
	p.send = qtwidgets.NewQPushButtonWithText("Send Signal", nil)
	p.enableSend()
	p.send.OnClicked(func(bool) { w.sendSignal() })
	row := qtwidgets.NewQHBoxLayout(nil)
	row.AddWidget(qtwidgets.NewQLabelWithText("Processes", nil))
	row.AddWidget(p.filter)
	row.AddSpacing(12)
	row.AddWidget(qtwidgets.NewQLabelWithText("Show as", nil))
	for _, b := range p.view.buttons {
		row.AddWidget(b)
	}
	row.AddStretch()
	row.AddWidget(qtwidgets.NewQLabelWithText("Signal", nil))
	row.AddWidget(p.signals)
	row.AddWidget(p.send)
	return row
}

// processAlignment returns how the column of the processes, and its
// heading, are aligned: the PIDs and names to the left, and the use of the
// processor and memory to the right.
func processAlignment(col int) qtcore.Alignment {
	if col == colProcessPID || col == colProcessName {
		return qtcore.AlignLeft | qtcore.AlignVCenter
	}
	return qtcore.AlignRight | qtcore.AlignVCenter
}

// applyProcessOrder sorts the processes as the settings say, as they were
// last sorted.
func (w *Window) applyProcessOrder() {
	col := max(slices.Index(processSorts[:], w.config.ProcessSort), 0)
	order := qtcore.AscendingOrder
	if w.config.ProcessOrder == settings.OrderDescending {
		order = qtcore.DescendingOrder
	}
	w.processes.tree.Header().SetSortIndicator(col, order)
}

// processOrderChanged sorts the processes by the column, as its
// heading was clicked, and saves how it is sorted in the settings.
func (w *Window) processOrderChanged(col int, order qtcore.SortOrder) {
	if col >= 0 && col < processColumns {
		sort, dir := processSorts[col], settings.OrderAscending
		if order == qtcore.DescendingOrder {
			dir = settings.OrderDescending
		}
		if w.config.ProcessSort != sort || w.config.ProcessOrder != dir {
			w.config.ProcessSort, w.config.ProcessOrder = sort, dir
			w.saveConfig()
		}
	}
	w.showProcesses()
}

// processViewChanged shows the processes chosen, as they are chosen to be
// shown, and saves the choice in the settings.
func (w *Window) processViewChanged() {
	filter, view := currentData(w.processes.filter), w.processes.view.current()
	if w.config.ProcessFilter != filter || w.config.ProcessView != view {
		w.config.ProcessFilter, w.config.ProcessView = filter, view
		w.saveConfig()
	}
	w.showProcesses()
}

// fitColumns makes the PIDs as wide as the largest of them, and gives each
// other column its share of the rest of the width of the header, which is
// that of the tree less its scroll bar, when the tree is resized or filled.
// The PIDs are measured by how many digits the largest has, not by Qt, which
// would measure every row.
func (p *processes) fitColumns() {
	header := p.tree.Header()
	largest := 0
	for _, proc := range p.shown {
		largest = max(largest, proc.PID)
	}
	digitCount := 1
	for n := largest; n >= 10; n /= 10 {
		digitCount++
	}
	width := header.Width()
	if width == p.lastHeaderWidth && digitCount == p.lastPIDDigits {
		return
	}
	p.lastHeaderWidth, p.lastPIDDigits = width, digitCount
	digits := strings.Repeat("8", digitCount)
	rowMetrics, headerMetrics := p.tree.FontMetrics(), header.FontMetrics()
	defer rowMetrics.Delete()
	defer headerMetrics.Delete()
	pid := max(rowMetrics.HorizontalAdvance(digits),
		headerMetrics.HorizontalAdvance(processHeadings[colProcessPID])+sortArrowRoom) + columnPadding
	header.ResizeSection(colProcessPID, pid)
	rest := max(width-pid, 0)
	total := 0
	for _, share := range processShares {
		total += share
	}
	for col := colProcessPID + 1; col < processColumns-1; col++ {
		header.ResizeSection(col, rest*processShares[col]/total)
	}
}

// nameProcessors writes in the heading of the column of how busy each process
// is how many processors there are, each of which is 100% of it: "CPU (8
// cores)". It is "CPU" while that is not known.
func (p *processes) nameProcessors(n int) {
	heading := processHeadings[colProcessCPU]
	switch {
	case n == 1:
		heading += " (1 core)"
	case n > 1:
		heading += fmt.Sprintf(" (%d cores)", n)
	}
	p.tree.HeaderItem().SetText(colProcessCPU, heading)
}

// sampleProcesses reads the processes, and lists them with how busy each was
// since they were last read, which is known from a process's second reading.
func (w *Window) sampleProcesses() {
	w.takeProcesses(w.source.Processes())
}

// takeProcesses lists a reading of the processes, or says what went wrong
// making it.
func (w *Window) takeProcesses(list []stats.Process, err error) {
	w.processes.report(err)
	if err != nil {
		return
	}
	w.processes.list = w.processes.usage.Update(w.now(), list, w.cpu.processors)
	w.processes.update(!w.started || w.processesVisible(), w.showProcesses)
}

// showProcesses lists the processes the settings choose in the tree, as a
// list or a tree, sorted as its header says, with nothing drawn until it is
// done. Each process keeps its item for as long as it is listed: only the
// cells that differ are written, an item is made for a process newly
// listed and deleted when its process no longer is, and one whose process
// is to be elsewhere is moved. The branches that were folded stay folded,
// the process chosen stays chosen, and the tree is scrolled as it was.
func (w *Window) showProcesses() {
	p := &w.processes
	p.filling = true
	defer func() { p.filling = false }()
	header := p.tree.Header()
	p.shown = filterProcesses(p.list, w.config.ProcessFilter, p.search.Text())
	column, descending := header.SortIndicatorSection(), header.SortIndicatorOrder() == qtcore.DescendingOrder
	tree := w.config.ProcessView == settings.ViewTree
	var depths []int
	if tree {
		p.shown, depths = treeOrder(p.shown, column, descending)
	} else {
		sortProcesses(p.shown, column, descending)
	}

	scroll := p.tree.VerticalScrollBar().Value()
	p.tree.SetUpdatesEnabled(false)
	defer p.tree.SetUpdatesEnabled(true)
	if p.tree.RootIsDecorated() != tree {
		p.tree.SetRootIsDecorated(tree)
		p.tree.SetItemsExpandable(tree)
	}

	// Each process is given its row, and each row where it is to be: rows
	// are those listed, in order, tops those of them at the top, and
	// parents the rows the last is under, from the top.
	rows := make([]*processRow, 0, len(p.shown))
	listed := make(map[stats.ProcessKey]bool, len(p.shown))
	var tops, parents []*processRow
	u := w.units()
	for i, proc := range p.shown {
		key := proc.Key()
		// No two processes are the same one, as the system has them; a
		// second would have the one item in two places.
		if listed[key] {
			continue
		}
		listed[key] = true
		row := p.rows[key]
		if row == nil {
			cells := processCells(proc, u)
			item := qtwidgets.NewQTreeWidgetItemWithStrings(cells[:])
			for col := range processColumns {
				item.SetTextAlignment(col, processAlignment(col))
			}
			row = &processRow{
				item:         item,
				cells:        cells,
				lastMeasured: proc.Measured,
				lastBusy:     proc.Busy,
				lastDecimal:  u.Decimal,
				unsure:       true,
			}
			p.rows[key], p.byItem[item.Ptr()] = row, row
		} else {
			updateRowCells(row, proc, u)
		}
		row.proc, row.below = proc.Process, row.below[:0]
		depth := 0
		if tree {
			depth = min(depths[i], len(parents))
		}
		parents = parents[:depth]
		if depth == 0 {
			row.above = nil
			tops = append(tops, row)
		} else {
			row.above = parents[depth-1]
			row.above.below = append(row.above.below, row)
		}
		parents = append(parents, row)
		rows = append(rows, row)
	}

	// The rows to be under another row are taken out of the tree first, so
	// that none is deleted with a row it was under.
	for _, row := range rows {
		if row.placed && row.parent != row.above {
			p.take(row)
		}
	}
	// The rows of processes no longer listed are deleted, each with those
	// still under it, which are no longer listed either.
	for key, row := range p.rows {
		if listed[key] {
			continue
		}
		delete(p.rows, key)
		delete(p.byItem, row.item.Ptr())
		if row.parent == nil || listed[row.parent.proc.Key()] {
			p.take(row)
			row.item.Delete()
		}
	}
	p.place(nil, &p.tops, tops, !tree)
	for _, row := range rows {
		if len(row.children) > 0 || len(row.below) > 0 {
			p.place(row, &row.children, row.below, false)
		}
	}

	if tree {
		if len(p.folded) > 0 {
			running := make(map[stats.ProcessKey]bool, len(p.list))
			for _, proc := range p.list {
				running[proc.Key()] = true
			}
			// What is kept of processes that have ended is forgotten.
			maps.DeleteFunc(p.folded, func(key stats.ProcessKey, _ bool) bool { return !running[key] })
		}
		// A branch is open unless it was folded. The tree is only told
		// where it does not have it so already.
		for _, row := range rows {
			if open := !p.folded[row.proc.Key()]; row.unsure || row.open != open {
				row.item.SetExpanded(open)
				row.open, row.unsure = open, false
			}
		}
	}
	var chosen *processRow
	if p.chosen != nil {
		if chosen = p.rows[p.chosen.Key()]; chosen == nil {
			p.chosen = nil
		}
	}
	if chosen == nil {
		p.tree.SetCurrentItem(nil)
		p.tree.ClearSelection()
	} else if current := p.tree.CurrentItem(); current == nil || current.Ptr() != chosen.item.Ptr() || !chosen.item.IsSelected() {
		// A row that was moved is no longer chosen in the tree.
		p.tree.SetCurrentItem(chosen.item)
	}
	if bar := p.tree.VerticalScrollBar(); bar.Value() != scroll {
		bar.SetValue(scroll)
	}
	p.enableSend()
	// The rows can have brought a scroll bar, which the header is narrowed
	// by, or a larger PID.
	p.fitColumns()
}

// take takes the row out of the tree, with the rows under it, its item kept
// to be put back or deleted.
func (p *processes) take(row *processRow) {
	if !row.placed {
		return
	}
	// What is taken is the item itself, now this side's to free.
	if row.parent == nil {
		i := slices.Index(p.tops, row)
		row.item = p.tree.TakeTopLevelItem(i)
		p.tops = slices.Delete(p.tops, i, i+1)
	} else {
		i := slices.Index(row.parent.children, row)
		row.item = row.parent.item.TakeChild(i)
		row.parent.children = slices.Delete(row.parent.children, i, i+1)
	}
	row.parent, row.placed = nil, false
}

// put notes that the row has been put in the tree under the parent, or at
// the top if that is nil. The tree forgets which branches of an item put in
// it were open, so those of the row and of every row under it are told to
// it again.
func put(row, parent *processRow) {
	row.parent, row.placed = parent, true
	var forget func(row *processRow)
	forget = func(row *processRow) {
		row.unsure = true
		for _, child := range row.children {
			forget(child)
		}
	}
	forget(row)
}

// place puts the rows wanted under the parent, or at the top of the tree if
// that is nil, in their order, where now are the rows there, every one of
// which is among those wanted. Unchanged prefix and suffix rows stay untouched,
// and where those left are already in relative order only the new rows are
// inserted. In a flat list (minimalMoves), a longest increasing subsequence of
// rows already in order is kept in place when moving only the rest takes fewer
// Qt calls than replacing the whole list; in a tree, replacing reordered
// branches in bulk collapses them until SetExpanded runs afterward, avoiding
// repeated QTreeView layout work on expanded subtrees.
func (p *processes) place(parent *processRow, now *[]*processRow, wanted []*processRow, minimalMoves bool) {
	if slices.Equal(*now, wanted) {
		return
	}
	defer func() { *now = append((*now)[:0], wanted...) }()
	if len(*now) > 0 {
		prefix := 0
		for prefix < len(*now) && prefix < len(wanted) && (*now)[prefix] == wanted[prefix] {
			prefix++
		}
		suffix := 0
		for suffix < len(*now)-prefix && suffix < len(wanted)-prefix &&
			(*now)[len(*now)-1-suffix] == wanted[len(wanted)-1-suffix] {
			suffix++
		}
		cur := (*now)[prefix : len(*now)-suffix]
		want := wanted[prefix : len(wanted)-suffix]
		// Fast zero-allocation check: if cur is already a subsequence of want,
		// only the newly added rows need to be inserted.
		inOrder, next := true, 0
		for _, row := range want {
			if next < len(cur) && cur[next] == row {
				next++
			} else if row.placed {
				inOrder = false
				break
			}
		}
		if inOrder {
			next = 0
			for j, row := range want {
				if next < len(cur) && cur[next] == row {
					next++
					continue
				}
				idx := prefix + j
				if parent == nil {
					p.tree.InsertTopLevelItem(idx, row.item)
				} else {
					parent.item.InsertChild(idx, row.item)
				}
				put(row, parent)
			}
			return
		}
		if minimalMoves {
			keep, kept := lisKeep(cur, want)
			removals := len(cur) - kept
			insertions := len(want) - kept
			if removals+insertions < len(*now) {
				for i := len(cur) - 1; i >= 0; i-- {
					if keep[i] {
						continue
					}
					idx := prefix + i
					cur[i].item = p.tree.TakeTopLevelItem(idx)
				}
				next = 0
				for j, row := range want {
					for next < len(cur) && !keep[next] {
						next++
					}
					if next < len(cur) && cur[next] == row {
						next++
						continue
					}
					p.tree.InsertTopLevelItem(prefix+j, row.item)
					put(row, parent)
				}
				return
			}
		}
	}
	var taken []*qtwidgets.QTreeWidgetItem
	if parent != nil {
		taken = parent.item.TakeChildren()
	} else {
		taken = make([]*qtwidgets.QTreeWidgetItem, len(*now))
		for i := len(taken) - 1; i >= 0; i-- {
			taken[i] = p.tree.TakeTopLevelItem(i)
		}
	}
	for i, row := range *now {
		row.item = taken[i]
	}
	items := make([]*qtwidgets.QTreeWidgetItem, len(wanted))
	for i, row := range wanted {
		items[i] = row.item
		put(row, parent)
	}
	if parent == nil {
		p.tree.AddTopLevelItems(items)
	} else {
		parent.item.AddChildren(items)
	}
}

// lisKeep finds a longest increasing subsequence of cur in the order of want,
// returning which indices of cur belong to it and how many there are. Every
// row in cur must appear in want.
func lisKeep(cur, want []*processRow) ([]bool, int) {
	if len(cur) == 0 {
		return nil, 0
	}
	pos := make(map[*processRow]int, len(want))
	for j, row := range want {
		pos[row] = j
	}
	tails := make([]int, 0, len(cur))
	tailIdx := make([]int, 0, len(cur))
	prev := make([]int, len(cur))
	for i, row := range cur {
		target := pos[row]
		lo, hi := 0, len(tails)
		for lo < hi {
			mid := (lo + hi) / 2
			if tails[mid] < target {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo == len(tails) {
			tails = append(tails, target)
			tailIdx = append(tailIdx, i)
		} else {
			tails[lo] = target
			tailIdx[lo] = i
		}
		if lo > 0 {
			prev[i] = tailIdx[lo-1]
		} else {
			prev[i] = -1
		}
	}
	keep := make([]bool, len(cur))
	for k := tailIdx[len(tailIdx)-1]; k >= 0; k = prev[k] {
		keep[k] = true
	}
	return keep, len(tails)
}

// fold keeps whether the branch of the process of the item is folded, as it
// was folded or opened.
func (p *processes) fold(item *qtwidgets.QTreeWidgetItem, folded bool) {
	if p.filling {
		return
	}
	row := p.byItem[item.Ptr()]
	if row == nil {
		return
	}
	row.open = !folded
	key := row.proc.Key()
	if folded {
		p.folded[key] = true
	} else {
		delete(p.folded, key)
	}
}

// formatBusy writes CPU percentage and cores used, avoiding formatting for
// the common idle 0.0% case.
func formatBusy(measured bool, busy float64) (cpu, cores string) {
	if !measured {
		return "—", "—"
	}
	if busy == 0 {
		return "0.0%", "0.0"
	}
	return chart.FormatPercent(busy), strconv.FormatFloat(busy/100, 'f', 1, 64)
}

// processCells writes what the tree lists of the process: its name, PID,
// how busy it was, and how many processors' worth of time that is ("—" while
// it is not known), and its memory, which is "—" for a thread of the kernel,
// which has none of its own.
func processCells(p usage.Process, u chart.Units) [processColumns]string {
	cpu, cores := formatBusy(p.Measured, p.Busy)
	mem := "—"
	if p.MemoryKnown() {
		mem = u.Size(float64(p.Memory))
	}
	return [processColumns]string{strconv.Itoa(p.PID), p.Name, cpu, cores, mem}
}

// updateRowCells updates only the columns of row whose raw values changed,
// avoiding string formatting for idle or steady processes.
func updateRowCells(row *processRow, proc usage.Process, u chart.Units) {
	if proc.Name != row.cells[colProcessName] {
		row.cells[colProcessName] = proc.Name
		row.item.SetText(colProcessName, proc.Name)
	}
	if proc.Measured != row.lastMeasured || proc.Busy != row.lastBusy {
		row.lastMeasured, row.lastBusy = proc.Measured, proc.Busy
		cpu, cores := formatBusy(proc.Measured, proc.Busy)
		if cpu != row.cells[colProcessCPU] {
			row.cells[colProcessCPU] = cpu
			row.item.SetText(colProcessCPU, cpu)
		}
		if cores != row.cells[colProcessCores] {
			row.cells[colProcessCores] = cores
			row.item.SetText(colProcessCores, cores)
		}
	}
	memKnown := proc.MemoryKnown()
	if memKnown != row.proc.MemoryKnown() || proc.Memory != row.proc.Memory || u.Decimal != row.lastDecimal {
		row.lastDecimal = u.Decimal
		mem := "—"
		if memKnown {
			mem = u.Size(float64(proc.Memory))
		}
		if mem != row.cells[colProcessMemory] {
			row.cells[colProcessMemory] = mem
			row.item.SetText(colProcessMemory, mem)
		}
	}
}

// compareFold compares a and b case-insensitively without allocating for ASCII
// names, falling back to strings.ToLower only if non-ASCII bytes appear.
func compareFold(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			return cmp.Compare(strings.ToLower(a), strings.ToLower(b))
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return cmp.Compare(ca, cb)
		}
	}
	return cmp.Compare(len(a), len(b))
}

// sortProcesses sorts the processes by the column, from the largest if
// descending; those of the same are sorted by PID. Those whose value is not
// known are taken to be less than any that is.
func sortProcesses(list []usage.Process, column int, descending bool) {
	known := func(ok bool, v float64) float64 {
		if !ok {
			return -1
		}
		return v
	}
	slices.SortStableFunc(list, func(a, b usage.Process) int {
		var c int
		switch column {
		case colProcessName:
			c = compareFold(a.Name, b.Name)
		case colProcessCPU, colProcessCores:
			// The cores used are how busy it was, in processors' worth.
			c = cmp.Compare(known(a.Measured, a.Busy), known(b.Measured, b.Busy))
		case colProcessMemory:
			c = cmp.Compare(known(a.MemoryKnown(), float64(a.Memory)), known(b.MemoryKnown(), float64(b.Memory)))
		}
		if descending {
			c = -c
		}
		if c == 0 {
			c = cmp.Compare(a.PID, b.PID)
			if descending && column == colProcessPID {
				c = -c
			}
		}
		return c
	})
}

// filterProcesses returns those of the processes the filter, one of the
// settings' Processes, chooses: every one, those of people, or the system's;
// and of those, the ones whose names hold what is searched for, whatever its
// case, or whose PIDs do, unless it is blank.
func filterProcesses(list []usage.Process, filter, search string) []usage.Process {
	search = strings.ToLower(strings.TrimSpace(search))
	if filter == settings.ProcessesAll && search == "" {
		return slices.Clone(list)
	}
	matched := make([]usage.Process, 0, len(list))
	for _, p := range list {
		if filter == settings.ProcessesUser && p.System() ||
			filter == settings.ProcessesSystem && !p.System() {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(p.Name), search) && !strings.Contains(strconv.Itoa(p.PID), search) {
			continue
		}
		matched = append(matched, p)
	}
	return matched
}

// treeOrder returns the processes as a tree, sorted as sortProcesses sorts
// them: each followed by those it started, among those listed, and those by
// theirs, and how deep in the tree each is. A process whose parent is not
// listed is at the top.
func treeOrder(list []usage.Process, column int, descending bool) ([]usage.Process, []int) {
	sortProcesses(list, column, descending)
	listed := make(map[int]bool, len(list))
	for _, p := range list {
		listed[p.PID] = true
	}
	children := map[int][]int{}
	var tops []int
	for i, p := range list {
		if p.PPID != p.PID && listed[p.PPID] {
			children[p.PPID] = append(children[p.PPID], i)
		} else {
			tops = append(tops, i)
		}
	}
	ordered := make([]usage.Process, 0, len(list))
	depths := make([]int, 0, len(list))
	done := make([]bool, len(list))
	var walk func(i, depth int)
	walk = func(i, depth int) {
		if done[i] {
			return
		}
		done[i] = true
		ordered = append(ordered, list[i])
		depths = append(depths, depth)
		for _, child := range children[list[i].PID] {
			walk(child, depth+1)
		}
	}
	for _, i := range tops {
		walk(i, 0)
	}
	// Processes that started each other in a ring, as the system would not
	// have them, are put at the top, so that none is left out.
	for i := range list {
		walk(i, 0)
	}
	return ordered, depths
}

// chooseProcess keeps which process is chosen in the tree, and lets it be
// sent a signal.
func (w *Window) chooseProcess() {
	p := &w.processes
	if p.filling {
		return
	}
	p.chosen = nil
	if items := p.tree.SelectedItems(); len(items) > 0 {
		if row := p.byItem[items[0].Ptr()]; row != nil {
			proc := row.proc
			p.chosen = &proc
		}
	}
	p.enableSend()
}

// enableSend lets a signal be sent while a process is chosen.
func (p *processes) enableSend() {
	p.send.SetEnabled(p.chosen != nil)
}

// sendSignal sends the signal chosen to the process chosen, and says in the
// status bar whether it was sent.
func (w *Window) sendSignal() {
	p := &w.processes
	signals := stats.Signals()
	i := p.signals.CurrentIndex()
	if p.chosen == nil || i < 0 || i >= len(signals) {
		return
	}
	s, proc := signals[i], *p.chosen
	what := fmt.Sprintf("%s (%d)", proc.Name, proc.PID)
	if err := w.source.Signal(proc, s.Number); err != nil {
		w.StatusBar().ShowMessage(fmt.Sprintf("%s could not be sent to %s: %v", s.Name, what, err))
		return
	}
	w.StatusBar().ShowMessage(fmt.Sprintf("Sent %s to %s", s.Name, what))
}

// iconOption is one of the choices of an iconChoice: its name, shown when
// the pointer rests on its button, the data it stands for, and how its icon
// is drawn.
type iconOption struct {
	name, data string
	draw       func(*qtgui.QPainter)
}

// iconChoice is a row of buttons with icons, of which one is chosen at a
// time, as the items of a dropdown are.
type iconChoice struct {
	options []iconOption
	buttons []*qtwidgets.QToolButton
}

// newIconChoice makes a button for each option, the first chosen, in a
// group kept by the parent.
func newIconChoice(parent qtcore.QObjectLike, options []iconOption) iconChoice {
	c := iconChoice{options: options}
	group := qtwidgets.NewQButtonGroup(parent)
	for i, o := range options {
		b := qtwidgets.NewQToolButton(nil)
		b.SetCheckable(true)
		b.SetChecked(i == 0)
		b.SetToolTip(o.name)
		b.SetAccessibleName(o.name)
		group.AddButton(b)
		c.buttons = append(c.buttons, b)
	}
	return c
}

// choose checks the button of the option with the data, if there is one.
func (c iconChoice) choose(data string) {
	for i, o := range c.options {
		if o.data == data {
			c.buttons[i].SetChecked(true)
		}
	}
}

// current returns the data of the option chosen.
func (c iconChoice) current() string {
	for i, b := range c.buttons {
		if b.IsChecked() {
			return c.options[i].data
		}
	}
	return ""
}

// onChanged calls changed whenever another option is chosen.
func (c iconChoice) onChanged(changed func()) {
	for _, b := range c.buttons {
		b.OnToggled(func(checked bool) {
			if checked {
				changed()
			}
		})
	}
}

// drawIcons draws the icon of each button in the colour, at the ratio of
// pixels.
func (c iconChoice) drawIcons(colour qtgui.QColor, ratio float64) {
	for i, o := range c.options {
		icon := paintedIcon(colour, ratio, o.draw)
		c.buttons[i].SetIcon(icon)
		icon.Delete()
	}
}
