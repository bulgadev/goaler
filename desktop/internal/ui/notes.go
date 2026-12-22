package ui

import (
	"image"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/x/explorer"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/doc"
	"goaler/desktop/internal/state"
)

// notesScreen is the notes workspace: a folder tree on the left and the
// open note on the right (one or the other in narrow windows).
type notesScreen struct {
	u *UI

	newDoc, newFolder, gear, cta, back Btn
	side                               Scroller
	folders                            map[int64]*folderRow
	items                              map[int64]*docItem
	collapsed                          map[int64]bool
	edit                               *folderEdit
	armed                              int64 // folder whose delete waits for a second click
	armedAt                            time.Time

	cur      *openDoc
	showDoc  bool // narrow windows: the note instead of the list
	narrow   bool
	started  bool
	creating bool
}

type folderRow struct {
	row, add, sub, ren, del Btn
	ctx                     struct{}
	turn                    tween
}

type docItem struct {
	Btn
	ctx struct{}
}

// folderEdit is the inline name input for a new or renamed folder.
type folderEdit struct {
	in      *Input
	parent  *int64 // new folder's parent
	rename  int64  // folder being renamed (0 = creating)
	focus   bool
	focused bool
}

func newNotesScreen(u *UI) *notesScreen {
	s := &notesScreen{u: u, folders: map[int64]*folderRow{}, items: map[int64]*docItem{}, collapsed: map[int64]bool{}}
	for _, id := range u.A.Cfg.Collapsed {
		s.collapsed[id] = true
	}
	return s
}

func (s *notesScreen) close() { s.closeDoc() }

func (s *notesScreen) flush() {
	if s.cur != nil {
		s.cur.saver.SaveNow()
	}
}

func (s *notesScreen) escape() {
	switch {
	case s.edit != nil:
		s.edit = nil
	case s.armed != 0:
		s.armed = 0
	case s.cur != nil && !s.cur.delAt.IsZero():
		s.cur.delAt = time.Time{}
	case s.narrow && s.showDoc:
		s.goBack()
	}
}

func (s *notesScreen) goBack() {
	s.flush()
	s.showDoc = false
}

// ---- the tree ----

type treeView struct {
	kids  map[int64][]api.Folder // by parent; 0 = top level
	docs  map[int64][]api.DocSummary
	count map[int64]int
	byID  map[int64]api.Folder
	order []folderAt // depth-first
}

type folderAt struct {
	f     api.Folder
	depth int
}

func buildTree(t *api.DocTree) *treeView {
	tv := &treeView{kids: map[int64][]api.Folder{}, docs: map[int64][]api.DocSummary{}, count: map[int64]int{}, byID: map[int64]api.Folder{}}
	if t == nil {
		return tv
	}
	for _, f := range t.Folders {
		tv.byID[f.ID] = f
	}
	parentOf := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		if _, ok := tv.byID[*p]; !ok {
			return 0
		}
		return *p
	}
	for _, f := range t.Folders {
		p := parentOf(f.ParentID)
		tv.kids[p] = append(tv.kids[p], f)
	}
	for _, d := range t.Docs {
		k := parentOf(d.FolderID)
		tv.docs[k] = append(tv.docs[k], d)
	}
	seen := map[int64]bool{}
	var walk func(p int64, depth int) int
	walk = func(p int64, depth int) int {
		n := len(tv.docs[p])
		for _, f := range tv.kids[p] {
			if seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			tv.order = append(tv.order, folderAt{f, depth})
			n += walk(f.ID, depth+1)
		}
		tv.count[p] = n
		return n
	}
	walk(0, 0)
	return tv
}

// under reports whether folder id is f or inside it.
func (tv *treeView) under(id, f int64) bool {
	for i := 0; i < 64 && id != 0; i++ {
		if id == f {
			return true
		}
		p := tv.byID[id].ParentID
		if p == nil {
			return false
		}
		id = *p
	}
	return false
}

func (s *notesScreen) frow(id int64) *folderRow {
	r := s.folders[id]
	if r == nil {
		r = &folderRow{}
		r.turn.Snap(b2f(!s.collapsed[id]))
		s.folders[id] = r
	}
	return r
}

func (s *notesScreen) item(id int64) *docItem {
	it := s.items[id]
	if it == nil {
		it = &docItem{}
		s.items[id] = it
	}
	return it
}

func (s *notesScreen) setCollapsed(id int64, c bool) {
	if c {
		s.collapsed[id] = true
	} else {
		delete(s.collapsed, id)
	}
	cfg := s.u.A.Cfg
	cfg.Collapsed = cfg.Collapsed[:0]
	for k := range s.collapsed {
		cfg.Collapsed = append(cfg.Collapsed, k)
	}
	_ = cfg.Save()
}

// ---- layout ----

func (s *notesScreen) Layout(gtx C) D {
	a := s.u.A
	size := gtx.Constraints.Max
	s.narrow = size.X < gtx.Dp(720)
	if !s.started && a.Tree != nil {
		s.started = true
		if id := a.Cfg.LastDoc; id != 0 && !s.narrow {
			for _, d := range a.Tree.Docs {
				if d.ID == id {
					s.open(id, nil)
					break
				}
			}
		}
	}
	if s.newDoc.Clicked(gtx) || s.cta.Clicked(gtx) {
		s.newNote(nil)
	}
	if s.newFolder.Clicked(gtx) {
		s.startCreate(nil)
	}
	if s.gear.Clicked(gtx) {
		s.u.openSettings()
	}
	if s.back.Clicked(gtx) {
		s.goBack()
	}
	if s.armed != 0 {
		if gtx.Now.Sub(s.armedAt) > 3*time.Second {
			s.armed = 0
		} else {
			gtx.Execute(op.InvalidateCmd{At: s.armedAt.Add(3*time.Second + time.Millisecond)})
		}
	}
	if s.cur != nil {
		s.cur.dialogs(gtx)
	}

	if s.narrow {
		if s.showDoc && s.cur != nil {
			return s.pane(gtx)
		}
		return s.sidebar(gtx, size.X)
	}
	sw := gtx.Dp(280)
	c, _ := rec(gtx, func(gtx C) D { return s.sidebar(gtx, sw) })
	at(gtx, image.Point{}, c)
	pg := gtx
	pg.Constraints = layout.Exact(image.Pt(size.X-sw, size.Y))
	pc, _ := rec(pg, s.pane)
	at(gtx, image.Pt(sw, 0), pc)
	return D{Size: size}
}

// ---- sidebar ----

func (s *notesScreen) sidebar(gtx C, w int) D {
	h := gtx.Constraints.Max.Y
	bg := cSidebar
	if s.narrow {
		bg = cBg
	}
	line := max(1, gtx.Dp(1))
	fill(gtx, image.Rect(0, 0, w, h), bg)
	if !s.narrow {
		fill(gtx, image.Rect(w-line, 0, w, h), cLine)
		w -= line
	}

	// Head: New note and New folder.
	padX, padY := gtx.Dp(12), gtx.Dp(10)
	bh := gtx.Dp(38)
	headH := padY*2 + bh
	fw := bh
	nw := w - 2*padX - fw - gtx.Dp(6)
	nc, _ := rec(gtx, func(gtx C) D {
		return s.newDoc.layout(gtx, .03, func(gtx C, hover, _ float32) D {
			r := image.Rect(0, 0, nw, bh)
			rad := gtx.Dp(8)
			rrect(gtx, r, rad, mix(cBg, cChip, hover))
			border(gtx, r, rad, gtx.Dp(1), mix(cLine, cChipLine, hover))
			lc, ld := rec(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return icPlus.Layout(gtx, 18, mix(cMuted, cInk, hover)) }),
					layout.Rigid(layout.Spacer{Width: 8}.Layout),
					layout.Rigid(func(gtx C) D { return txt(14, font.Medium, cInk).Layout(gtx, "New note") }),
				)
			})
			at(gtx, image.Pt((nw-ld.Size.X)/2, (bh-ld.Size.Y)/2), lc)
			return D{Size: r.Max}
		})
	})
	at(gtx, image.Pt(padX, padY), nc)
	fc, _ := rec(gtx, func(gtx C) D {
		return s.newFolder.layout(gtx, .05, func(gtx C, hover, _ float32) D {
			r := image.Rect(0, 0, fw, bh)
			rad := gtx.Dp(8)
			rrect(gtx, r, rad, mix(cBg, cChip, hover))
			border(gtx, r, rad, gtx.Dp(1), mix(cLine, cChipLine, hover))
			return centerIn(gtx, r.Max, func(gtx C) D { return icFolderPlus.Layout(gtx, 18, mix(cMuted, cInk, hover)) })
		})
	})
	at(gtx, image.Pt(padX+nw+gtx.Dp(6), padY), fc)
	fill(gtx, image.Rect(0, headH-line, w, headH), cLine)

	// Foot: settings.
	footH := gtx.Dp(52)
	fill(gtx, image.Rect(0, h-footH, w, h-footH+line), cLine)
	gc, gd := rec(gtx, func(gtx C) D { return IconButton(gtx, &s.gear, icGear, IconStyle{}) })
	at(gtx, image.Pt(gtx.Dp(12), h-footH+(footH-gd.Size.Y)/2), gc)

	// The list.
	lg := gtx
	lg.Constraints = layout.Exact(image.Pt(w, max(0, h-headH-footH)))
	lc, _ := rec(lg, func(gtx C) D { return s.side.Layout(gtx, s.list) })
	at(gtx, image.Pt(0, headH), lc)
	return D{Size: image.Pt(gtx.Constraints.Max.X, h)}
}

func (s *notesScreen) list(gtx C) D {
	a := s.u.A
	tv := buildTree(a.Tree)
	w := gtx.Constraints.Max.X
	gtx.Constraints.Min.X = w
	var rows []layout.FlexChild
	add := func(f layout.Widget) { rows = append(rows, layout.Rigid(f)) }
	if e := s.edit; e != nil && e.rename == 0 && e.parent == nil {
		add(func(gtx C) D { return s.editRow(gtx, 0) })
	}
	var walk func(p int64, depth int)
	walk = func(p int64, depth int) {
		for _, f := range tv.kids[p] {
			f, depth := f, depth
			if e := s.edit; e != nil && e.rename == f.ID {
				add(func(gtx C) D { return s.editRow(gtx, depth) })
			} else {
				add(func(gtx C) D { return s.folderRow(gtx, tv, f, depth) })
			}
			if s.collapsed[f.ID] {
				continue
			}
			if e := s.edit; e != nil && e.rename == 0 && e.parent != nil && *e.parent == f.ID {
				add(func(gtx C) D { return s.editRow(gtx, depth+1) })
			}
			walk(f.ID, depth+1)
			for _, d := range tv.docs[f.ID] {
				d := d
				add(func(gtx C) D { return s.docRow(gtx, tv, d, depth+1) })
			}
		}
	}
	walk(0, 0)
	for _, d := range tv.docs[0] {
		d := d
		add(func(gtx C) D { return s.docRow(gtx, tv, d, 0) })
	}
	d := layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	d.Size.Y += gtx.Dp(48)
	return d
}

// rightClicked reports a secondary-button press on tag; the caller
// registers tag on the area with event.Op.
func rightClicked(gtx C, tag event.Tag) bool {
	hit := false
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Buttons.Contain(pointer.ButtonSecondary) {
			hit = true
		}
	}
	return hit
}

func (s *notesScreen) folderRow(gtx C, tv *treeView, f api.Folder, depth int) D {
	r := s.frow(f.ID)
	a := s.u.A
	if r.row.Clicked(gtx) {
		s.setCollapsed(f.ID, !s.collapsed[f.ID])
	}
	if r.add.Clicked(gtx) {
		id := f.ID
		s.newNote(&id)
	}
	if r.sub.Clicked(gtx) {
		id := f.ID
		s.startCreate(&id)
	}
	if r.ren.Clicked(gtx) {
		s.startRename(f)
	}
	if r.del.Clicked(gtx) {
		if s.armed == f.ID {
			s.armed = 0
			a.DeleteFolder(f.ID, func(bool) {})
		} else {
			s.armed, s.armedAt = f.ID, gtx.Now
		}
	}
	if rightClicked(gtx, &r.ctx) {
		s.folderMenu(tv, f)
	}
	w := gtx.Constraints.Max.X
	h := gtx.Dp(38)
	actH := r.add.Hovered() || r.sub.Hovered() || r.ren.Hovered() || r.del.Hovered()
	hovered := r.row.Hovered() || actH || s.armed == f.ID
	open := r.turn.Animate(gtx, b2f(!s.collapsed[f.ID]), 150*time.Millisecond)
	line := max(1, gtx.Dp(1))
	actS := gtx.Dp(24)
	actW := 4*actS + 3*line
	padL := gtx.Dp(unit.Dp(8 + 16*depth))
	r.row.layout(gtx, 0, func(gtx C, hover, _ float32) D {
		size := image.Pt(w, h)
		event.Op(gtx.Ops, &r.ctx)
		fill(gtx, image.Rectangle{Max: size}, withAlpha(cHover, hover))
		fill(gtx, image.Rect(0, h-line, w, h), cLine)
		x := padL
		// Chevron, pointing down when open.
		cs := gtx.Dp(20)
		cc := recOnly(gtx, func(gtx C) D {
			return centerIn(gtx, image.Pt(cs, cs), func(gtx C) D { return icChevron.Layout(gtx, 14, cFaint) })
		})
		t := op.Affine(rotateAround(image.Pt(x+cs/2, h/2), open*1.5707964)).Push(gtx.Ops)
		at(gtx, image.Pt(x, (h-cs)/2), cc)
		t.Pop()
		x += cs + gtx.Dp(6)
		at(gtx, image.Pt(x, (h-gtx.Dp(16))/2), recOnly(gtx, func(gtx C) D { return icFolder.Layout(gtx, 16, cMuted) }))
		x += gtx.Dp(16 + 6)
		right := gtx.Dp(8)
		if hovered {
			right += actW
		} else {
			n := strconv.Itoa(tv.count[f.ID])
			nc, nd := rec(gtx, func(gtx C) D { return txt(12, font.Normal, cFaint).Layout(gtx, n) })
			at(gtx, image.Pt(w-right-gtx.Dp(4)-nd.Size.X, (h-nd.Size.Y)/2), nc)
			right += nd.Size.X + gtx.Dp(8+6)
		}
		ng := gtx
		ng.Constraints.Max.X = max(0, w-x-right)
		nc, nd := rec(ng, func(gtx C) D { return txt(14, font.Medium, cInk).Layout(gtx, f.Name) })
		at(gtx, image.Pt(x, (h-nd.Size.Y)/2), nc)
		return D{Size: size}
	})
	if hovered {
		// Siblings above the row, so their clicks don't toggle it.
		x := w - gtx.Dp(8) - actW
		for i, b := range []*Btn{&r.add, &r.sub, &r.ren, &r.del} {
			ic := []*Icon{icPlus, icFolderPlus, icEdit, icTrash}[i]
			armed := b == &r.del && s.armed == f.ID
			bc := recOnly(gtx, func(gtx C) D {
				return b.layout(gtx, .06, func(gtx C, hover, _ float32) D {
					sz := image.Pt(actS, actS)
					bg := withAlpha(argb(0x245f6368), hover)
					col := mix(cMuted, cInk, hover)
					if armed {
						bg, col = cDangerSoft, cDanger
					}
					rrect(gtx, image.Rectangle{Max: sz}, gtx.Dp(4), bg)
					return centerIn(gtx, sz, func(gtx C) D { return ic.Layout(gtx, 14, col) })
				})
			})
			at(gtx, image.Pt(x+i*(actS+line), (h-actS)/2), bc)
		}
	}
	return D{Size: image.Pt(w, h)}
}

func (s *notesScreen) docRow(gtx C, tv *treeView, d api.DocSummary, depth int) D {
	it := s.item(d.ID)
	if it.Clicked(gtx) {
		s.open(d.ID, nil)
	}
	if rightClicked(gtx, &it.ctx) {
		s.docMenu(tv, d)
	}
	title := d.Title
	active := s.cur != nil && s.cur.id == d.ID
	if active && s.cur.ready {
		title = s.cur.title.Text()
	}
	title = strings.TrimSpace(title)
	if s.narrow && !s.showDoc {
		active = false
	}
	w := gtx.Constraints.Max.X
	return it.layout(gtx, 0, func(gtx C, hover, _ float32) D {
		event.Op(gtx.Ops, &it.ctx)
		padY := unit.Dp(11)
		if depth > 0 {
			padY = 9
		}
		padX := unit.Dp(14)
		tSize, pSize := unit.Sp(14.5), unit.Sp(12.5)
		inset := layout.Inset{Top: padY, Bottom: padY, Left: padX + unit.Dp(16*depth), Right: padX}
		c, dims := rec(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = w
			return inset.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						if title == "" {
							return italic(gtx, func(gtx C) D { return txt(tSize, font.Normal, cFaint).Layout(gtx, "Untitled") })
						}
						return txt(tSize, font.Medium, cInk).Layout(gtx, title)
					}),
					layout.Rigid(func(gtx C) D {
						if d.Snippet == "" {
							return D{}
						}
						return layout.Inset{Top: 2}.Layout(gtx, func(gtx C) D {
							return txt(pSize, font.Normal, cMuted).Layout(gtx, d.Snippet)
						})
					}),
				)
			})
		})
		size := image.Pt(w, dims.Size.Y)
		bg := withAlpha(cHover, hover)
		if active {
			bg = cAccentSoft
		}
		fill(gtx, image.Rectangle{Max: size}, bg)
		if active {
			fill(gtx, image.Rect(0, 0, gtx.Dp(3), size.Y), cAccent)
		}
		line := max(1, gtx.Dp(1))
		fill(gtx, image.Rect(0, size.Y-line, w, size.Y), cLine)
		c.Add(gtx.Ops)
		return D{Size: size}
	})
}

// italic slants w around its baseline (the fonts have no italic faces).
func italic(gtx C, w layout.Widget) D {
	c, d := rec(gtx, w)
	by := float32(d.Size.Y - d.Baseline)
	t := op.Affine(f32.AffineId().Shear(f32.Pt(0, by), -.2, 0)).Push(gtx.Ops)
	c.Add(gtx.Ops)
	t.Pop()
	return d
}

func (s *notesScreen) editRow(gtx C, depth int) D {
	e := s.edit
	if e.focus {
		e.focus = false
		e.in.Focus(gtx)
	}
	if e.in.Submitted(gtx) {
		s.commitEdit()
		return D{}
	}
	if e.in.Focused(gtx) {
		e.focused = true
	} else if e.focused {
		// Clicked away: keep a typed name, drop an empty one.
		s.commitEdit()
		return D{}
	}
	w := gtx.Constraints.Max.X
	padL := unit.Dp(12 + 16*depth)
	c, d := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = w
		return layout.Inset{Top: 6, Bottom: 6, Left: padL, Right: 10}.Layout(gtx, func(gtx C) D {
			ic, id := rec(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return layout.Inset{Top: 3, Bottom: 3, Left: 6, Right: 6}.Layout(gtx, func(gtx C) D {
					return e.in.Layout(gtx, InputStyle{Size: 14, Bare: true})
				})
			})
			r := image.Rectangle{Max: id.Size}
			rrect(gtx, r, gtx.Dp(4), cBg)
			border(gtx, r, gtx.Dp(4), gtx.Dp(1), cAccent)
			ic.Add(gtx.Ops)
			return id
		})
	})
	fill(gtx, image.Rectangle{Max: d.Size}, cBg)
	line := max(1, gtx.Dp(1))
	fill(gtx, image.Rect(0, d.Size.Y-line, w, d.Size.Y), cLine)
	c.Add(gtx.Ops)
	return d
}

func (s *notesScreen) startCreate(parent *int64) {
	if parent != nil {
		s.setCollapsed(*parent, false)
	}
	s.edit = &folderEdit{in: NewInput("Folder name", true), parent: parent, focus: true}
}

func (s *notesScreen) startRename(f api.Folder) {
	in := NewInput("Folder name", true)
	in.SetText(f.Name)
	in.SetCaret(in.Len(), 0)
	s.edit = &folderEdit{in: in, rename: f.ID, focus: true}
}

func (s *notesScreen) commitEdit() {
	e := s.edit
	s.edit = nil
	if e == nil {
		return
	}
	name := strings.TrimSpace(e.in.Text())
	if name == "" {
		return
	}
	a := s.u.A
	if e.rename != 0 {
		a.RenameFolder(e.rename, name, func(bool) {})
		return
	}
	a.CreateFolder(name, e.parent, func(*api.Folder) {})
}

// ---- context menus ----

func (s *notesScreen) pressAnchor() image.Rectangle {
	p := s.u.pressAt
	return image.Rectangle{Min: p, Max: p}
}

func (s *notesScreen) folderMenu(tv *treeView, f api.Folder) {
	a := s.u.A
	id := f.ID
	s.u.OpenMenu(&Menu{Anchor: s.pressAnchor(), MinW: 190, Items: []MenuItem{
		{Label: "New note", Icon: icPlus, Act: func() { s.newNote(&id) }},
		{Label: "New subfolder", Icon: icFolderPlus, Act: func() { s.startCreate(&id) }},
		{Label: "Rename", Icon: icEdit, Act: func() { s.startRename(f) }},
		{Label: "Move to", Icon: icMove, Act: func() { s.moveMenu(tv, f.ParentID, true, f.ID, func(p *int64) { a.MoveFolder(id, p, func(bool) {}) }) }},
		{Label: "Delete folder", Icon: icTrash, Danger: true, Act: func() { a.DeleteFolder(id, func(bool) {}) }},
	}})
}

func (s *notesScreen) docMenu(tv *treeView, d api.DocSummary) {
	a := s.u.A
	id := d.ID
	items := []MenuItem{{Label: "Open", Icon: icNote, Act: func() { s.open(id, nil) }}}
	if len(tv.order) > 0 {
		items = append(items, MenuItem{Label: "Move to", Icon: icMove, Act: func() {
			s.moveMenu(tv, d.FolderID, false, 0, func(p *int64) { a.MoveDoc(id, p, func(bool) {}) })
		}})
	}
	s.u.OpenMenu(&Menu{Anchor: s.pressAnchor(), MinW: 170, Items: items})
}

// moveMenu lists the destinations: the top level, then every folder (but a
// moving folder and what is inside it).
func (s *notesScreen) moveMenu(tv *treeView, cur *int64, folder bool, self int64, move func(*int64)) {
	top := "No folder"
	if folder {
		top = "Top level"
	}
	items := []MenuItem{{Label: top, Checked: cur == nil, Act: func() {
		if cur != nil {
			move(nil)
		}
	}}}
	for _, fa := range tv.order {
		fa := fa
		if folder && tv.under(fa.f.ID, self) {
			continue
		}
		here := cur != nil && *cur == fa.f.ID
		items = append(items, MenuItem{Label: fa.f.Name, Indent: fa.depth, Checked: here, Icon: icFolder, Act: func() {
			if !here {
				id := fa.f.ID
				move(&id)
			}
		}})
	}
	s.u.OpenMenu(&Menu{Anchor: s.pressAnchor(), MinW: 200, Items: items})
}

// ---- opening, creating, closing ----

func (s *notesScreen) newNote(folder *int64) {
	if s.creating {
		return
	}
	s.creating = true
	if folder != nil {
		s.setCollapsed(*folder, false)
	}
	s.u.A.CreateDoc(folder, "", nil, func(d *api.Doc) {
		s.creating = false
		if d == nil {
			return
		}
		s.open(d.ID, d)
		if s.cur != nil {
			s.cur.focusTitle = true
		}
	})
}

func (s *notesScreen) closeDoc() {
	o := s.cur
	if o == nil {
		return
	}
	s.cur = nil
	o.closed = true
	o.saver.Close()
	s.u.CloseDialog(o.conflictDlg)
	s.u.CloseDialog(o.goneDlg)
	if o.body.link != nil {
		s.u.CloseDialog(o.body.link.dlg)
	}
}

func (s *notesScreen) open(id int64, pre *api.Doc) {
	s.showDoc = true
	if s.cur != nil && s.cur.id == id {
		return
	}
	s.closeDoc()
	a := s.u.A
	o := &openDoc{s: s, id: id, d: doc.New(nil), title: NewInput("Untitled", true), openedAt: time.Now()}
	o.body = newBodyEditor(s.u, o.d)
	o.body.scroll = &o.scroll
	o.body.onUp = func() { o.focusTitle = true; s.u.invalidate() }
	o.size = NewInput("", true)
	o.size.Filter = "0123456789"
	o.size.Alignment = text.Middle
	o.saver = state.NewSaver(a, id, o.snapshot)
	s.cur = o
	if a.Cfg.LastDoc != id {
		a.Cfg.LastDoc = id
		_ = a.Cfg.Save()
	}
	if pre != nil {
		o.show(pre.Title, pre.Blocks)
		v := pre.Version
		o.saver.Loaded(&v, false)
		o.base = v
		return
	}
	o.load()
}

// ---- the open note ----

type openDoc struct {
	s        *notesScreen
	id       int64
	d        *doc.Doc
	body     *bodyEditor
	title    *Input
	saver    *state.Saver
	openedAt time.Time

	ready   bool
	failed  string
	retry   Btn
	draft   bool // showing unsent local edits
	base    int64
	rev     int
	ttl     string
	closed  bool
	fetches int

	scroll     Scroller
	canvasTag  struct{}
	folderBtn  Btn
	folderSize image.Point
	focusTitle bool
	focusBody  bool

	tb      [13]Btn
	minus   Btn
	plus    Btn
	size    *Input
	copyBtn Btn
	dlBtn   Btn
	delBtn  Btn
	delAt   time.Time
	delT    tween
	uploads int // images being uploaded
	flash   string
	flashTo time.Time

	conflictDlg                   *Dialog
	goneDlg                       *Dialog
	keep, theirs, discard, revive Btn
}

func (o *openDoc) snapshot() (string, []api.Block) {
	return o.title.Text(), o.d.Snapshot()
}

func (o *openDoc) show(title string, blocks []api.Block) {
	o.d.Load(blocks)
	o.title.SetText(title)
	o.rev, o.ttl = o.d.Rev, title
	o.ready, o.failed = true, ""
}

func (o *openDoc) load() {
	a := o.s.u.A
	id := o.id
	lock := a.DocLock(id)
	go func() {
		lock.Lock()
		draft, cached := a.ReadLocal(id)
		lock.Unlock()
		a.Post(func() {
			if o.closed {
				return
			}
			switch {
			case draft != nil && draft.Base != nil:
				o.show(draft.Title, draft.Blocks)
				o.saver.Loaded(draft.Base, true)
				o.base = *draft.Base
				o.draft = true
				o.saver.Edited()
			case cached != nil:
				o.show(cached.Title, cached.Blocks)
				v := cached.Version
				o.saver.Loaded(&v, false)
				o.base = v
			}
			o.fetch()
		})
	}()
}

// fetch gets the server's copy; it replaces what is shown only when there
// are no local edits (the saver sorts those out, with a 409 if needed).
func (o *openDoc) fetch() {
	a := o.s.u.A
	o.fetches++
	state.Async(a, func() (api.Doc, error) { return a.API.Doc(o.id) }, func(d api.Doc, err error) {
		if o.closed {
			return
		}
		if err != nil {
			if a.SessionRejected(err) {
				return
			}
			if api.StatusOf(err) == 404 && !o.draft {
				o.s.closeDoc()
				a.ForgetDoc(o.id)
				a.Say("This note was deleted.")
				return
			}
			if !o.ready {
				o.failed = api.Message(err)
			}
			return
		}
		a.StoreDoc(d)
		if o.draft {
			return
		}
		if o.ready && (o.d.Rev != o.rev || o.title.Text() != o.ttl) {
			return
		}
		if o.ready && o.base == d.Version {
			return
		}
		o.show(d.Title, d.Blocks)
		v := d.Version
		o.saver.Loaded(&v, false)
		o.base = v
	})
}

// watch tells the saver about edits.
func (o *openDoc) watch() {
	if !o.ready || o.closed {
		return
	}
	if t := o.title.Text(); o.d.Rev != o.rev || t != o.ttl {
		o.rev, o.ttl = o.d.Rev, t
		o.saver.Edited()
	}
}

func (o *openDoc) folderID() *int64 {
	t := o.s.u.A.Tree
	if t == nil {
		return nil
	}
	for _, d := range t.Docs {
		if d.ID == o.id {
			return d.FolderID
		}
	}
	return nil
}

// ---- conflict and deleted-elsewhere dialogs ----

func (o *openDoc) dialogs(gtx C) {
	u := o.s.u
	if o.saver.Conflict != nil && o.conflictDlg == nil {
		o.conflictDlg = u.OpenDialog(&Dialog{Width: 420, Content: func(gtx C) D {
			return o.choice(gtx, "Changed somewhere else", "This note was saved on another device since you opened it.",
				&o.theirs, "Use theirs", &o.keep, "Keep mine")
		}})
	}
	if o.saver.Gone && o.goneDlg == nil {
		o.goneDlg = u.OpenDialog(&Dialog{Width: 420, Content: func(gtx C) D {
			return o.choice(gtx, "Deleted somewhere else", "This note was deleted on another device. Your text is still here.",
				&o.discard, "Discard", &o.revive, "Keep as new note")
		}})
	}
	a := u.A
	if o.keep.Clicked(gtx) {
		o.saver.KeepMine()
		u.CloseDialog(o.conflictDlg)
		o.conflictDlg = nil
	}
	if o.theirs.Clicked(gtx) {
		o.saver.UseTheirs(func(d api.Doc) {
			o.show(d.Title, d.Blocks)
			o.base = d.Version
		})
		o.draft = false
		u.CloseDialog(o.conflictDlg)
		o.conflictDlg = nil
	}
	if o.discard.Clicked(gtx) {
		u.CloseDialog(o.goneDlg)
		o.saver.Stop()
		o.s.closeDoc()
		a.ForgetDoc(o.id)
	}
	if o.revive.Clicked(gtx) {
		title, blocks := o.snapshot()
		folder := o.folderID()
		u.CloseDialog(o.goneDlg)
		dlg := o.goneDlg
		a.CreateDoc(folder, title, blocks, func(d *api.Doc) {
			if d == nil {
				// Not created (offline?): ask again later.
				if o.goneDlg == dlg {
					o.goneDlg = nil
				}
				return
			}
			o.saver.Stop()
			a.ForgetDoc(o.id)
			if o.s.cur == o {
				o.s.cur = nil
				o.closed = true
			}
			o.s.open(d.ID, d)
		})
	}
}

func (o *openDoc) choice(gtx C, title, msg string, b1 *Btn, l1 string, b2 *Btn, l2 string) D {
	c, dims := rec(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.UniformInset(24).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return txt(20, font.Medium, cInk).Layout(gtx, title) }),
				layout.Rigid(vgap(8)),
				layout.Rigid(func(gtx C) D { return Text{Size: 14, Color: cMuted, LineHeight: 1.5}.Layout(gtx, msg) }),
				layout.Rigid(vgap(20)),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return Button(gtx, b1, l1, ButtonStyle{Kind: btnText}) }),
						layout.Rigid(layout.Spacer{Width: 8}.Layout),
						layout.Rigid(func(gtx C) D { return Button(gtx, b2, l2, ButtonStyle{Small: true}) }),
					)
				}),
			)
		})
	})
	rrect(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(8), cBg)
	c.Add(gtx.Ops)
	return dims
}

// ---- doc pane ----

func (s *notesScreen) pane(gtx C) D {
	size := gtx.Constraints.Max
	fill(gtx, image.Rectangle{Max: size}, cBg)
	o := s.cur
	if o == nil {
		bc, bd := rec(gtx, func(gtx C) D { return Button(gtx, &s.cta, "New note", ButtonStyle{Icon: icPlus}) })
		at(gtx, image.Pt((size.X-bd.Size.X)/2, (size.Y-bd.Size.Y)/2), bc)
		return D{Size: size}
	}
	if !o.ready {
		if o.retry.Clicked(gtx) {
			o.failed = ""
			o.fetch()
		}
		tc, td := rec(gtx, o.toolbar)
		at(gtx, image.Point{}, tc)
		rest := image.Rect(0, td.Size.Y, size.X, size.Y)
		switch {
		case o.failed != "":
			c, d := rec(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return txt(15, font.Normal, cMuted).Layout(gtx, o.failed) }),
					layout.Rigid(vgap(12)),
					layout.Rigid(func(gtx C) D { return Button(gtx, &o.retry, "Retry", ButtonStyle{Kind: btnSecondary, Small: true}) }),
				)
			})
			at(gtx, image.Pt((size.X-d.Size.X)/2, rest.Min.Y+(rest.Dy()-d.Size.Y)/2), c)
		case gtx.Now.Sub(o.openedAt) > 300*time.Millisecond:
			c, d := rec(gtx, func(gtx C) D { return Spinner(gtx, 28, cFaint) })
			at(gtx, image.Pt((size.X-d.Size.X)/2, rest.Min.Y+(rest.Dy()-d.Size.Y)/2), c)
		default:
			gtx.Execute(op.InvalidateCmd{At: o.openedAt.Add(301 * time.Millisecond)})
		}
		return D{Size: size}
	}
	tc, td := rec(gtx, o.toolbar)
	cg := gtx
	cg.Constraints = layout.Exact(image.Pt(size.X, max(0, size.Y-td.Size.Y)))
	cc, _ := rec(cg, o.canvas)
	at(gtx, image.Pt(0, td.Size.Y), cc)
	at(gtx, image.Point{}, tc)
	o.watch()
	return D{Size: size}
}

func (o *openDoc) canvas(gtx C) D {
	if o.focusBody {
		o.focusBody = false
		o.body.Focus(gtx)
	}
	return o.scroll.Layout(gtx, func(gtx C) D {
		s := o.s
		W := gtx.Constraints.Max.X
		win := s.u.win
		padX := max(gtx.Dp(24), win.X*5/100)
		top, bottom := gtx.Dp(32), gtx.Dp(96)
		if s.narrow {
			padX, top, bottom = gtx.Dp(16), gtx.Dp(8), gtx.Dp(120)
		}
		sheetW := min(gtx.Dp(780), max(0, W-2*padX))
		x0 := (W - sheetW) / 2
		sg := gtx
		sg.Constraints = layout.Constraints{Max: image.Pt(sheetW, 1<<24)}

		// Clicks in the margins put the caret at the end of the body.
		for {
			ev, ok := gtx.Event(pointer.Filter{Target: &o.canvasTag, Kinds: pointer.Press})
			if !ok {
				break
			}
			if e, ok := ev.(pointer.Event); ok && e.Buttons.Contain(pointer.ButtonPrimary) {
				o.d.DocEnd(false)
				o.body.moved()
				o.body.Focus(gtx)
			}
		}

		y := top
		var parts []func()
		if s.u.A.Tree != nil && len(s.u.A.Tree.Folders) > 0 {
			fc, fd := rec(sg, o.folderPill)
			fy := y
			parts = append(parts, func() { at(gtx, image.Pt(x0, fy), fc) })
			y += fd.Size.Y + gtx.Dp(8)
		}
		tc, td := rec(sg, o.titleField)
		ty := y
		parts = append(parts, func() { at(gtx, image.Pt(x0, ty), tc) })
		y += td.Size.Y + gtx.Dp(14)

		o.body.offY = y
		minH := win.Y * 55 / 100
		bc, bd := rec(sg, func(gtx C) D { return o.body.Layout(gtx, minH, "Start writing...") })
		by := y
		y += bd.Size.Y + bottom
		size := image.Pt(W, y)

		area := clip.Rect{Max: size}.Push(gtx.Ops)
		event.Op(gtx.Ops, &o.canvasTag)
		pointer.CursorText.Add(gtx.Ops)
		area.Pop()
		for _, p := range parts {
			p()
		}
		at(gtx, image.Pt(x0, by), bc)
		return D{Size: size}
	})
}

func (o *openDoc) titleField(gtx C) D {
	for {
		ev, ok := gtx.Event(key.Filter{Focus: &o.title.Editor, Name: key.NameDownArrow})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			o.d.DocStart(false)
			o.body.moved()
			o.body.Focus(gtx)
		}
	}
	if o.title.Submitted(gtx) {
		o.d.DocStart(false)
		o.body.moved()
		o.body.Focus(gtx)
	}
	if o.focusTitle {
		o.focusTitle = false
		o.title.Focus(gtx)
		n := o.title.Len()
		o.title.SetCaret(n, n)
	}
	size := unit.Sp(32)
	if o.s.narrow {
		size = 26
	}
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return o.title.Layout(gtx, InputStyle{Size: size, Weight: font.SemiBold, Bare: true, Hint: cPlace, LineHeight: 1.25})
}

func (o *openDoc) folderPill(gtx C) D {
	s := o.s
	tv := buildTree(s.u.A.Tree)
	cur := o.folderID()
	if o.folderBtn.Clicked(gtx) {
		id := o.id
		a := s.u.A
		s.moveMenu(tv, cur, false, 0, func(p *int64) { a.MoveDoc(id, p, func(bool) {}) })
		s.u.menu.Anchor = s.u.anchorOf(&o.folderBtn, o.folderSize)
	}
	label := "No folder"
	if cur != nil {
		if f, ok := tv.byID[*cur]; ok {
			label = f.Name
		}
	}
	d := o.folderBtn.layout(gtx, 0, func(gtx C, hover, _ float32) D {
		col := mix(cMuted, cInk, hover)
		c, d := rec(gtx, func(gtx C) D {
			return layout.Inset{Top: 2, Bottom: 2, Left: 6, Right: 8}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return icFolder.Layout(gtx, 15, col) }),
					layout.Rigid(layout.Spacer{Width: 6}.Layout),
					layout.Rigid(func(gtx C) D {
						gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(280))
						return Text{Size: 13, Color: col, MaxLines: 1, LineHeight: 1.6}.Layout(gtx, label)
					}),
					layout.Rigid(layout.Spacer{Width: 4}.Layout),
					layout.Rigid(func(gtx C) D { return icChevDown.Layout(gtx, 14, col) }),
				)
			})
		})
		rrect(gtx, image.Rectangle{Max: d.Size}, gtx.Dp(6), withAlpha(cHover, hover))
		c.Add(gtx.Ops)
		return d
	})
	o.folderSize = d.Size
	return d
}

// ---- toolbar ----

const (
	tbBold = iota
	tbItalic
	tbUnder
	tbStrike
	tbH1
	tbH2
	tbBullet
	tbNumber
	tbQuote
	tbCode
	tbSpoiler
	tbImage
	tbBack
)

func blockDefaultPx(t string) int {
	switch t {
	case doc.H1:
		return 28
	case doc.H2:
		return 22
	case doc.H3:
		return 18
	case doc.Code:
		return 14
	}
	return 16
}

func (o *openDoc) currentSize() int {
	if n := o.d.SizeAtCaret(); n > 0 {
		return n
	}
	b := o.d.Blocks[o.d.Caret.B]
	return blockDefaultPx(b.Type)
}

func (o *openDoc) applySize(n int) {
	n = max(10, min(72, n))
	if n == blockDefaultPx(o.d.Blocks[o.d.Caret.B].Type) {
		n = 0
	}
	o.d.SetSize(n)
	o.body.edited()
}

func (o *openDoc) toolbarEvents(gtx C) {
	d := o.d
	acted := false
	attrs := map[int]doc.Attr{tbBold: doc.AttrB, tbItalic: doc.AttrI, tbUnder: doc.AttrU, tbStrike: doc.AttrS}
	for i, at := range attrs {
		if o.tb[i].Clicked(gtx) {
			d.ToggleAttr(at)
			acted = true
		}
	}
	types := map[int]string{tbH1: doc.H1, tbH2: doc.H2, tbBullet: doc.Bullet, tbNumber: doc.Number, tbQuote: doc.Quote}
	for i, t := range types {
		if o.tb[i].Clicked(gtx) {
			d.ToggleType(t)
			acted = true
		}
	}
	if o.tb[tbCode].Clicked(gtx) {
		d.ToggleAttr(doc.AttrCode)
		acted = true
	}
	if o.tb[tbSpoiler].Clicked(gtx) {
		d.ToggleAttr(doc.AttrSpoiler)
		acted = true
	}
	if o.tb[tbImage].Clicked(gtx) {
		o.addImages()
	}
	if o.tb[tbBack].Clicked(gtx) {
		o.s.goBack()
	}
	if o.minus.Clicked(gtx) {
		o.applySize(o.currentSize() - 2)
		acted = true
	}
	if o.plus.Clicked(gtx) {
		o.applySize(o.currentSize() + 2)
		acted = true
	}
	if o.size.Submitted(gtx) {
		if n, err := strconv.Atoi(o.size.Text()); err == nil {
			o.applySize(n)
		}
		acted = true
	}
	if !o.size.Focused(gtx) {
		if v := strconv.Itoa(o.currentSize()); o.size.Text() != v {
			o.size.SetText(v)
		}
	}
	if acted {
		o.body.edited()
		o.focusBody = true
	}
	if o.copyBtn.Clicked(gtx) {
		md := doc.Markdown(o.title.Text(), d.Blocks)
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(md))})
		o.say(gtx, "Copied MD")
	}
	if o.dlBtn.Clicked(gtx) {
		o.export()
	}
	if o.delBtn.Clicked(gtx) {
		if !o.delAt.IsZero() && gtx.Now.Sub(o.delAt) < 3*time.Second {
			o.delAt = time.Time{}
			o.remove()
		} else {
			o.delAt = gtx.Now
		}
	}
	if !o.delAt.IsZero() {
		if gtx.Now.Sub(o.delAt) >= 3*time.Second {
			o.delAt = time.Time{}
		} else {
			gtx.Execute(op.InvalidateCmd{At: o.delAt.Add(3*time.Second + time.Millisecond)})
		}
	}
}

func (o *openDoc) say(gtx C, s string) {
	o.flash, o.flashTo = s, gtx.Now.Add(2*time.Second)
	gtx.Execute(op.InvalidateCmd{At: o.flashTo.Add(time.Millisecond)})
}

// addImages uploads images from a file dialog and puts each at the caret.
func (o *openDoc) addImages() {
	s := o.s
	s.u.pickImages(func(files [][]byte) {
		for _, data := range files {
			o.uploads++
			s.u.A.UploadImage(data, func(img *api.Image) {
				o.uploads--
				if img == nil {
					return
				}
				ref := doc.ImageRef{ID: img.ID, W: img.Width, H: img.Height}
				switch cur := s.cur; {
				case !o.closed:
					o.d.InsertImage(ref)
					o.body.edited()
					o.watch()
				case cur != nil && cur.id == o.id && cur.ready:
					cur.d.DocEnd(false) // closed and opened again meanwhile
					cur.d.InsertImage(ref)
					cur.watch()
				default:
					s.u.A.AppendImage(o.id, *img)
				}
			})
		}
	})
}

func (o *openDoc) export() {
	u := o.s.u
	a := u.A
	md := doc.Markdown(o.title.Text(), o.d.Blocks)
	name := docFilename(o.title.Text())
	o.saver.SaveNow()
	if u.Exp == nil {
		o.flash, o.flashTo = "Export failed", time.Now().Add(2*time.Second)
		return
	}
	go func() {
		w, err := u.Exp.CreateFile(name)
		if err == nil {
			_, err = io.WriteString(w, md)
			if cerr := w.Close(); err == nil {
				err = cerr
			}
		}
		a.Post(func() {
			switch {
			case err == explorer.ErrUserDecline:
				return
			case err != nil:
				o.flash = "Export failed"
			default:
				o.flash = "Exported .md"
			}
			o.flashTo = time.Now().Add(2 * time.Second)
			a.After(2*time.Second+10*time.Millisecond, func() {})
		})
	}()
}

// docFilename is the server's export name: a lowercase slug of the title.
func docFilename(title string) string {
	var b strings.Builder
	sep := false
	for _, r := range strings.TrimSpace(title) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
			sep = false
		case r == '-' || r == '_' || unicode.IsSpace(r):
			if !sep && b.Len() > 0 {
				b.WriteByte('-')
				sep = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-_")
	if slug == "" {
		return "untitled.md"
	}
	return slug + ".md"
}

func (o *openDoc) remove() {
	s := o.s
	a := s.u.A
	o.saver.Pause()
	a.DeleteDoc(o.id, func(ok bool) {
		if !ok {
			o.saver.Edited()
			return
		}
		o.saver.Stop()
		if s.cur == o {
			s.cur = nil
			o.closed = true
			s.showDoc = false
			a.Cfg.LastDoc = 0
			_ = a.Cfg.Save()
		}
	})
}

// tbButton is the web's .tb-btn: 30dp, muted, chip-yellow when active.
func tbButton(gtx C, b *Btn, active bool, content func(gtx C, col colorT) D) D {
	h := gtx.Dp(30)
	return b.layout(gtx, .07, func(gtx C, hover, _ float32) D {
		col := mix(cMuted, cInk, hover)
		if active {
			col = cInk
		}
		c, d := rec(gtx, func(gtx C) D {
			return layout.Inset{Left: 7, Right: 7}.Layout(gtx, func(gtx C) D { return content(gtx, col) })
		})
		size := image.Pt(max(h, d.Size.X), h)
		bg := withAlpha(cHover, hover)
		if active {
			bg = cChip
		}
		rrect(gtx, image.Rectangle{Max: size}, gtx.Dp(5), bg)
		at(gtx, image.Pt((size.X-d.Size.X)/2, (h-d.Size.Y)/2), c)
		return D{Size: size}
	})
}

func (o *openDoc) toolbar(gtx C) D {
	o.toolbarEvents(gtx)
	d := o.d
	narrow := o.s.narrow
	W := gtx.Constraints.Max.X
	line := max(1, gtx.Dp(1))
	padX, padY := gtx.Dp(14), gtx.Dp(6)
	if narrow {
		padX = gtx.Dp(10)
	}
	icon := func(b *Btn, ic *Icon, active bool) layout.Widget {
		return func(gtx C) D {
			return tbButton(gtx, b, active, func(gtx C, col colorT) D { return ic.Layout(gtx, 17, col) })
		}
	}
	label := func(i int, s string, t Text, deco func(gtx C, d D, col colorT)) layout.Widget {
		return func(gtx C) D {
			var active bool
			switch i {
			case tbBold:
				active = d.AttrActive(doc.AttrB)
			case tbItalic:
				active = d.AttrActive(doc.AttrI)
			case tbUnder:
				active = d.AttrActive(doc.AttrU)
			case tbStrike:
				active = d.AttrActive(doc.AttrS)
			case tbH1:
				active = d.BlockType() == doc.H1
			case tbH2:
				active = d.BlockType() == doc.H2
			}
			return tbButton(gtx, &o.tb[i], active, func(gtx C, col colorT) D {
				t.Color = col
				t.MaxLines = 1
				var dd D
				if i == tbItalic {
					dd = italic(gtx, func(gtx C) D { return t.Layout(gtx, s) })
				} else {
					dd = t.Layout(gtx, s)
				}
				if deco != nil {
					deco(gtx, dd, col)
				}
				return dd
			})
		}
	}
	thin := func(gtx C, dd D, col colorT, mid bool) {
		y := dd.Size.Y - dd.Baseline + gtx.Dp(2)
		if mid {
			y = dd.Size.Y/2 + gtx.Dp(1)
		}
		fill(gtx, image.Rect(0, y, dd.Size.X, y+max(1, gtx.Dp(1))), col)
	}
	sep := func(gtx C) D {
		if narrow {
			return D{}
		}
		return layout.Inset{Left: 6, Right: 6}.Layout(gtx, func(gtx C) D {
			s := image.Pt(line, gtx.Dp(20))
			fill(gtx, image.Rectangle{Max: s}, cLine)
			return D{Size: s}
		})
	}

	items := []layout.Widget{

		label(tbBold, "B", Text{Size: 14, Weight: font.Bold}, nil),
		label(tbItalic, "I", Text{Size: 15}, nil),
		label(tbUnder, "U", Text{Size: 14}, func(gtx C, dd D, col colorT) { thin(gtx, dd, col, false) }),
		label(tbStrike, "S", Text{Size: 14}, func(gtx C, dd D, col colorT) { thin(gtx, dd, col, true) }),
		sep,
	}
	if !narrow {
		items = append(items, o.sizeBox, sep)
	}
	items = append(items,
		label(tbH1, "H1", Text{Size: 13, Weight: font.SemiBold}, nil),
		label(tbH2, "H2", Text{Size: 13, Weight: font.SemiBold}, nil),
		sep,
		icon(&o.tb[tbBullet], icListUl, d.BlockType() == doc.Bullet),
		icon(&o.tb[tbNumber], icListOl, d.BlockType() == doc.Number),
		icon(&o.tb[tbQuote], icQuote, d.BlockType() == doc.Quote),
		icon(&o.tb[tbCode], icCode, d.AttrActive(doc.AttrCode)),
		icon(&o.tb[tbSpoiler], icEyeOff, d.AttrActive(doc.AttrSpoiler)),
		icon(&o.tb[tbImage], icImage, false),
	)

	// Right side: status, copy, download, delete.
	status := o.saver.Status
	if o.uploads > 0 {
		status = "Uploading…"
	}
	if gtx.Now.Before(o.flashTo) {
		status = o.flash
	}
	armed := !o.delAt.IsZero()
	rc, rd := rec(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				if status == "" {
					return D{}
				}
				col := cFaint
				if status == "Saving…" {
					col = cMuted
				}
				return layout.Inset{Left: 8, Right: 8}.Layout(gtx, func(gtx C) D { return txt(12, font.Normal, col).Layout(gtx, status) })
			}),
			layout.Rigid(icon(&o.copyBtn, icCopy, false)),
			layout.Rigid(layout.Spacer{Width: 4}.Layout),
			layout.Rigid(icon(&o.dlBtn, icDownload, false)),
			layout.Rigid(layout.Spacer{Width: 4}.Layout),
			layout.Rigid(func(gtx C) D { return o.deleteBtn(gtx, armed) }),
		)
	})

	// The formatting buttons wrap onto more rows when they don't fit. In
	// narrow windows they get their own row under back and the actions.
	gap := gtx.Dp(2)
	rowH := gtx.Dp(30)
	maxW := W - 2*padX - rd.Size.X - gtx.Dp(8)
	y0 := 0
	if narrow {
		maxW = W - 2*padX
		y0 = rowH + 2*gap
	}
	type placed struct {
		c op.CallOp
		p image.Point
	}
	var ps []placed
	x, y := 0, y0
	ig := gtx
	ig.Constraints.Min = image.Point{}
	for _, it := range items {
		c, dd := rec(ig, it)
		if dd.Size.X == 0 {
			continue
		}
		if x > 0 && x+dd.Size.X > maxW {
			x, y = 0, y+rowH+gap*2
		}
		ps = append(ps, placed{c, image.Pt(x, y+(rowH-dd.Size.Y)/2)})
		x += dd.Size.X + gap
	}
	contentH := y + rowH
	h := max(gtx.Dp(46), contentH+2*padY)
	fill(gtx, image.Rect(0, 0, W, h), cBg)
	fill(gtx, image.Rect(0, h-line, W, h), cLine)
	top := (h - contentH) / 2
	for _, p := range ps {
		at(gtx, p.p.Add(image.Pt(padX, top)), p.c)
	}
	if narrow {
		bc := recOnly(ig, icon(&o.tb[tbBack], icBack, false))
		at(gtx, image.Pt(padX, top), bc)
	}
	at(gtx, image.Pt(W-padX-rd.Size.X, top+(rowH-rd.Size.Y)/2), rc)
	return D{Size: image.Pt(W, h)}
}

func (o *openDoc) deleteBtn(gtx C, armed bool) D {
	p := o.delT.Animate(gtx, b2f(armed), 170*time.Millisecond)
	h := gtx.Dp(30)
	return o.delBtn.layout(gtx, .07, func(gtx C, hover, _ float32) D {
		col := mix(mix(cMuted, cInk, hover), cDanger, p)
		ic := gtx.Dp(17)
		lw := measure(gtx, txt(13, font.Medium, cDanger), "Delete?").X
		pad := gtx.Dp(7) + int(float32(gtx.Dp(3))*p)
		w := max(h, ic+2*pad+int(float32(lw+gtx.Dp(5))*p))
		size := image.Pt(w, h)
		bg := mix(withAlpha(cHover, hover), cDangerSoft, p)
		rrect(gtx, image.Rectangle{Max: size}, gtx.Dp(5), bg)
		x := (w - ic - int(float32(lw+gtx.Dp(5))*p)) / 2
		at(gtx, image.Pt(x, (h-ic)/2), recOnly(gtx, func(gtx C) D { return icTrash.Layout(gtx, 17, col) }))
		if p > 0 {
			defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
			lc, ld := rec(gtx, func(gtx C) D { return txt(13, font.Medium, withAlpha(cDanger, p)).Layout(gtx, "Delete?") })
			at(gtx, image.Pt(x+ic+gtx.Dp(5), (h-ld.Size.Y)/2), lc)
		}
		return D{Size: size}
	})
}

func (o *openDoc) sizeBox(gtx C) D {
	h := gtx.Dp(30)
	sw, iw := gtx.Dp(24), gtx.Dp(40)
	line := max(1, gtx.Dp(1))
	w := 2*sw + iw + 2*line
	size := image.Pt(w, h)
	r := image.Rectangle{Max: size}
	rad := gtx.Dp(5)
	rrect(gtx, r, rad, cBg)
	cl := clip.UniformRRect(r, rad).Push(gtx.Ops)
	step := func(b *Btn, s string) op.CallOp {
		return recOnly(gtx, func(gtx C) D {
			return b.layout(gtx, 0, func(gtx C, hover, _ float32) D {
				sz := image.Pt(sw, h)
				fill(gtx, image.Rectangle{Max: sz}, withAlpha(cHover, hover))
				return centerIn(gtx, sz, func(gtx C) D { return txt(15, font.Normal, mix(cMuted, cInk, hover)).Layout(gtx, s) })
			})
		})
	}
	at(gtx, image.Point{}, step(&o.minus, "−"))
	fill(gtx, image.Rect(sw, 0, sw+line, h), cLine)
	focused := o.size.Focused(gtx)
	if focused {
		fill(gtx, image.Rect(sw+line, 0, sw+line+iw, h), cHover)
	}
	ic := recOnly(gtx, func(gtx C) D {
		gtx.Constraints = layout.Exact(image.Pt(iw, h))
		return layout.Center.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = iw
			gtx.Constraints.Max.X = iw
			return o.size.Layout(gtx, InputStyle{Size: 13, Bare: true})
		})
	})
	at(gtx, image.Pt(sw+line, 0), ic)
	fill(gtx, image.Rect(sw+line+iw, 0, sw+2*line+iw, h), cLine)
	at(gtx, image.Pt(sw+2*line+iw, 0), step(&o.plus, "+"))
	cl.Pop()
	border(gtx, r, rad, line, cLine)
	return D{Size: size}
}
