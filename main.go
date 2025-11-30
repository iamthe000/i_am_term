package main

import (
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
)

// ExplorerState represents the state of the explorer
type ExplorerState int

const (
	StateWelcome      ExplorerState = iota // Splash screen
	StateNormal                            // Normal browsing
	StateInput                             // Typing text
	StateConfirm                           // Yes/No dialog
	StateEditorSelect                      // Choosing editor
)

// UI Constants
const (
	ColorHeaderBg = tcell.ColorDarkBlue
	ColorHeaderFg = tcell.ColorWhite
	ColorDir      = tcell.ColorBlue
	ColorFile     = tcell.ColorWhite
	ColorSelected = tcell.ColorDarkCyan
	ColorInfo     = tcell.ColorDarkGray
	ColorPopupBg  = tcell.ColorWhite
	ColorPopupFg  = tcell.ColorBlack
)

type Explorer struct {
	screen          tcell.Screen
	currentPath     string
	files           []fs.FileInfo
	selected        int // Index in 'files'
	offset          int // Scroll offset
	state           ExplorerState

	// Input/Dialog handling
	inputBuffer     string
	inputPrompt     string
	confirmPrompt   string
	confirmAction   func() // Action to execute on 'y'

	// Editor Selection
	editorOptions   []string
	editorSelectIdx int
	targetFile      string // File waiting to be opened

	// Clipboard
	clipboard       string
	clipboardAction string // "copy" or "move"

	// Settings
	showHidden      bool

	// Message handling
	message         string
	messageTimer    *time.Timer
}

// ParentDir dummy struct
type ParentDir struct{}

func (p *ParentDir) Name() string       { return ".." }
func (p *ParentDir) Size() int64        { return 0 }
func (p *ParentDir) Mode() fs.FileMode  { return fs.ModeDir }
func (p *ParentDir) ModTime() time.Time { return time.Time{} }
func (p *ParentDir) IsDir() bool        { return true }
func (p *ParentDir) Sys() interface{}   { return nil }

func NewExplorer() (*Explorer, error) {
	screen, err := tcell.NewScreen()
	if err != nil {
		return nil, err
	}
	if err := screen.Init(); err != nil {
		return nil, err
	}

	wd, err := os.Getwd()
	if err != nil {
		screen.Fini()
		return nil, err
	}

	e := &Explorer{
		screen:        screen,
		currentPath:   wd,
		state:         StateWelcome, // Start with Welcome Screen
		showHidden:    false,
		editorOptions: []string{"nano", "vim", "nvim", "code", "Custom Command..."},
	}

	if err := e.loadFiles(); err != nil {
		screen.Fini()
		return nil, err
	}

	return e, nil
}

// --- Logic: File Loading & Sorting ---

func (e *Explorer) loadFiles() error {
	entries, err := os.ReadDir(e.currentPath)
	if err != nil {
		e.setMessage(fmt.Sprintf("Error reading dir: %v", err))
		return err
	}

	var files []fs.FileInfo
	for _, entry := range entries {
		// Hidden file handling
		if !e.showHidden && strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err == nil {
			files = append(files, info)
		}
	}

	// Sort: Directories first, then alphabetical
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDir() != files[j].IsDir() {
			return files[i].IsDir() // Directories first
		}
		return strings.ToLower(files[i].Name()) < strings.ToLower(files[j].Name())
	})

	// Add Parent Dir at the top
	e.files = make([]fs.FileInfo, 0, len(files)+1)
	e.files = append(e.files, &ParentDir{})
	e.files = append(e.files, files...)

	// Adjust selection/offset if out of bounds
	if e.selected >= len(e.files) {
		e.selected = len(e.files) - 1
	}
	if e.selected < 0 {
		e.selected = 0
	}

	return nil
}

// --- Logic: Helpers ---

func humanizeSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func (e *Explorer) setMessage(text string) {
	e.message = text
	if e.messageTimer != nil {
		e.messageTimer.Stop()
	}
	e.messageTimer = time.AfterFunc(5*time.Second, func() {
		e.message = ""
		e.screen.PostEvent(nil) // Trigger redraw
	})
}

// --- UI: Drawing ---

func (e *Explorer) drawText(x, y, maxWidth int, style tcell.Style, text string) {
	runes := []rune(text)
	for i := 0; i < maxWidth; i++ {
		var r rune = ' '
		if i < len(runes) {
			r = runes[i]
		}
		e.screen.SetContent(x+i, y, r, nil, style)
	}
}

// Draw a box with a border
func (e *Explorer) drawBox(x, y, w, h int, style tcell.Style, title string) {
	// Corners
	e.screen.SetContent(x, y, tcell.RuneULCorner, nil, style)
	e.screen.SetContent(x+w-1, y, tcell.RuneURCorner, nil, style)
	e.screen.SetContent(x, y+h-1, tcell.RuneLLCorner, nil, style)
	e.screen.SetContent(x+w-1, y+h-1, tcell.RuneLRCorner, nil, style)

	// Horizontal lines
	for i := 1; i < w-1; i++ {
		e.screen.SetContent(x+i, y, tcell.RuneHLine, nil, style)
		e.screen.SetContent(x+i, y+h-1, tcell.RuneHLine, nil, style)
	}

	// Vertical lines
	for i := 1; i < h-1; i++ {
		e.screen.SetContent(x, y+i, tcell.RuneVLine, nil, style)
		e.screen.SetContent(x+w-1, y+i, tcell.RuneVLine, nil, style)
	}

	// Fill background
	for i := 1; i < w-1; i++ {
		for j := 1; j < h-1; j++ {
			e.screen.SetContent(x+i, y+j, ' ', nil, style)
		}
	}

	// Title
	if title != "" {
		e.drawText(x+2, y, w-4, style, fmt.Sprintf(" %s ", title))
	}
}

func (e *Explorer) draw() {
	e.screen.Clear()
	width, height := e.screen.Size()

	if e.state == StateWelcome {
		e.drawWelcome(width, height)
		e.screen.Show()
		return
	}

	// 1. Header
	header := fmt.Sprintf(" DIR: %s ", e.currentPath)
	if e.clipboard != "" {
		icon := "COPY"
		if e.clipboardAction == "move" {
			icon = "CUT"
		}
		header += fmt.Sprintf(" | [%s: %s]", icon, filepath.Base(e.clipboard))
	}
	e.drawText(0, 0, width, tcell.StyleDefault.Background(ColorHeaderBg).Foreground(ColorHeaderFg).Bold(true), header)

	// 2. Message Area
	msgStyle := tcell.StyleDefault.Foreground(tcell.ColorYellow)
	if strings.HasPrefix(e.message, "Success") {
		msgStyle = tcell.StyleDefault.Foreground(tcell.ColorGreen)
	} else if strings.HasPrefix(e.message, "Error") {
		msgStyle = tcell.StyleDefault.Foreground(tcell.ColorRed)
	}
	e.drawText(0, 1, width, msgStyle, " "+e.message)

	// 3. File List
	listTop := 2
	listBottom := height - 2 // Leave room for footer
	maxVisible := listBottom - listTop

	// Headers for columns
	colNameW := width - 35
	if colNameW < 20 {
		colNameW = 20
	}
	headerStyle := tcell.StyleDefault.Underline(true)
	e.drawText(2, listTop, colNameW, headerStyle, "Name")
	e.drawText(colNameW+2, listTop, 10, headerStyle, "Size")
	e.drawText(colNameW+14, listTop, 18, headerStyle, "Modified")
	listTop++ // Move content down

	// Ensure offset is valid
	if e.selected < e.offset {
		e.offset = e.selected
	}
	if e.selected >= e.offset+maxVisible {
		e.offset = e.selected - maxVisible + 1
	}

	for i := 0; i < maxVisible; i++ {
		idx := i + e.offset
		if idx >= len(e.files) {
			break
		}

		file := e.files[idx]
		y := listTop + i
		style := tcell.StyleDefault

		// Selection Highlight
		prefix := "  "
		if idx == e.selected {
			style = style.Background(ColorSelected).Foreground(tcell.ColorWhite)
			prefix = "> "
		}

		// Name formatting
		name := file.Name()
		if file.IsDir() {
			if _, ok := file.(*ParentDir); ok {
				style = style.Foreground(tcell.ColorYellow).Bold(true)
			} else {
				style = style.Foreground(ColorDir).Bold(true)
				name += string(os.PathSeparator)
			}
		} else {
			style = style.Foreground(ColorFile)
		}

		e.drawText(0, y, colNameW+2, style, prefix+name)

		sizeStr := ""
		if !file.IsDir() {
			sizeStr = humanizeSize(file.Size())
		}
		e.drawText(colNameW+2, y, 10, style, sizeStr)

		timeStr := ""
		if _, ok := file.(*ParentDir); !ok {
			timeStr = file.ModTime().Format("06-01-02 15:04")
		}
		e.drawText(colNameW+14, y, 18, style, timeStr)
	}

	// 4. Footer
	footer := " Enter:Open | y:Copy | x:Cut | p:Paste | d:Delete | n:New | r:Rename | h:Hidden | e:Shell | q:Quit "
	e.drawText(0, height-1, width, tcell.StyleDefault.Background(tcell.ColorDarkGray).Foreground(tcell.ColorWhite), footer)

	// 5. Popups
	if e.state == StateInput || e.state == StateConfirm {
		e.drawInputPopup(width, height)
	} else if e.state == StateEditorSelect {
		e.drawEditorPopup(width, height)
	}

	e.screen.Show()
}

func (e *Explorer) drawWelcome(w, h int) {
	// Simple tech-y background fill
	bgStyle := tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.ColorGreen)
	e.screen.Fill(' ', bgStyle)

	// ASCII Art Logo
	logo := []string{
		`   I AM Term                             `,
		` ___     _   __  __   _____              `,
		`|_ _|   /_\ |  \/  | |_   _|__ _ _ _ __  `,
		` | |   / _ \| |\/| |   | |/ -_) '_| '  \ `,
		`|___| /_/ \_\_|  |_|   |_|\___|_| |_|_|_|`,
		`                                         `,
		`           - GO FILE MANAGER -           `,
	}

	// Draw Center Box
	boxW, boxH := 60, len(logo)+6
	boxX, boxY := (w-boxW)/2, (h-boxH)/2

	// Box Border
	e.drawBox(boxX, boxY, boxW, boxH, bgStyle, "")

	// Draw Logo
	for i, line := range logo {
		// Center text in box
		padding := (boxW - len(line)) / 2
		if padding < 0 {
			padding = 0
		}
		e.drawText(boxX+padding, boxY+2+i, len(line), bgStyle.Bold(true), line)
	}

	msg := "Press [Enter] to Initialize System..."
	e.drawText(boxX+(boxW-len(msg))/2, boxY+boxH-2, len(msg), bgStyle.Blink(true), msg)
}

func (e *Explorer) drawInputPopup(w, h int) {
	pw, ph := 50, 7
	px, py := (w-pw)/2, (h-ph)/2
	style := tcell.StyleDefault.Background(ColorPopupBg).Foreground(ColorPopupFg)

	e.drawBox(px, py, pw, ph, style, "System Input")

	// Prompt
	prompt := e.inputPrompt
	if e.state == StateConfirm {
		prompt = e.confirmPrompt
	}
	e.drawText(px+2, py+2, pw-4, style.Bold(true), prompt)

	if e.state == StateInput {
		input := e.inputBuffer
		e.drawText(px+2, py+4, pw-4, style.Underline(true), input)
		e.screen.SetContent(px+2+len(input), py+4, ' ', nil, style.Background(tcell.ColorBlack))
	} else if e.state == StateConfirm {
		e.drawText(px+2, py+4, pw-4, style, "Press (y) to confirm, (n/Esc) to cancel")
	}
}

func (e *Explorer) drawEditorPopup(w, h int) {
	// Calculate size based on options
	pw, ph := 40, len(e.editorOptions)+4
	px, py := (w-pw)/2, (h-ph)/2
	style := tcell.StyleDefault.Background(ColorPopupBg).Foreground(ColorPopupFg)

	e.drawBox(px, py, pw, ph, style, "Select Editor")
	e.drawText(px+2, py+1, pw-4, style.Dim(true), fmt.Sprintf("Open: %s", e.targetFile))

	for i, opt := range e.editorOptions {
		y := py + 3 + i
		optStyle := style
		prefix := "[ ] "
		if i == e.editorSelectIdx {
			optStyle = style.Background(tcell.ColorDarkBlue).Foreground(tcell.ColorWhite)
			prefix = "[*] "
		}
		e.drawText(px+2, y, pw-4, optStyle, prefix+opt)
	}
}

// --- Event Handling ---

func (e *Explorer) Run() error {
	defer e.screen.Fini()
	e.draw()

	for {
		ev := e.screen.PollEvent()
		switch ev := ev.(type) {
		case *tcell.EventResize:
			e.screen.Sync()
			e.draw()
		case *tcell.EventKey:
			if e.state == StateWelcome {
				if ev.Key() == tcell.KeyEnter || ev.Key() == tcell.KeyEscape {
					e.state = StateNormal
				}
			} else if e.state == StateInput {
				e.handleInputKeys(ev)
			} else if e.state == StateConfirm {
				e.handleConfirmKeys(ev)
			} else if e.state == StateEditorSelect {
				e.handleEditorKeys(ev)
			} else {
				if quit := e.handleNormalKeys(ev); quit {
					return nil
				}
			}
			e.draw()
		}
	}
}

func (e *Explorer) handleEditorKeys(ev *tcell.EventKey) {
	switch ev.Key() {
	case tcell.KeyEscape:
		e.state = StateNormal
		e.setMessage("Cancelled open")
	case tcell.KeyUp:
		e.editorSelectIdx--
		if e.editorSelectIdx < 0 {
			e.editorSelectIdx = len(e.editorOptions) - 1
		}
	case tcell.KeyDown:
		e.editorSelectIdx++
		if e.editorSelectIdx >= len(e.editorOptions) {
			e.editorSelectIdx = 0
		}
	case tcell.KeyEnter:
		selected := e.editorOptions[e.editorSelectIdx]
		e.state = StateNormal
		if strings.Contains(selected, "Custom") {
			e.startInput(fmt.Sprintf("Open '%s' with:", e.targetFile), "exec_open")
		} else {
			// Extract command name (e.g., "code (VSCode)" -> "code")
			cmd := strings.Split(selected, " ")[0]
			e.openFileInEditor(cmd, e.targetFile)
		}
	}
}

func (e *Explorer) handleInputKeys(ev *tcell.EventKey) {
	switch ev.Key() {
	case tcell.KeyEnter:
		e.state = StateNormal
		e.processInput()
	case tcell.KeyEscape:
		e.state = StateNormal
		e.inputBuffer = ""
		e.setMessage("Cancelled")
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if len(e.inputBuffer) > 0 {
			runes := []rune(e.inputBuffer)
			e.inputBuffer = string(runes[:len(runes)-1])
		}
	case tcell.KeyRune:
		e.inputBuffer += string(ev.Rune())
	}
}

func (e *Explorer) handleConfirmKeys(ev *tcell.EventKey) {
	if ev.Key() == tcell.KeyEscape || ev.Rune() == 'n' || ev.Rune() == 'N' {
		e.state = StateNormal
		e.setMessage("Cancelled")
		return
	}
	if ev.Key() == tcell.KeyEnter || ev.Rune() == 'y' || ev.Rune() == 'Y' {
		e.state = StateNormal
		if e.confirmAction != nil {
			e.confirmAction()
		}
	}
}

func (e *Explorer) handleNormalKeys(ev *tcell.EventKey) bool {
	switch ev.Key() {
	case tcell.KeyCtrlC, tcell.KeyEscape:
		return true // Quit
	case tcell.KeyUp:
		e.moveSelection(-1)
	case tcell.KeyDown:
		e.moveSelection(1)
	case tcell.KeyPgUp:
		e.moveSelection(-10)
	case tcell.KeyPgDn:
		e.moveSelection(10)
	case tcell.KeyHome:
		e.selected = 0
		e.offset = 0
	case tcell.KeyEnd:
		e.selected = len(e.files) - 1
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		e.goParent()
	case tcell.KeyLeft:
		e.goParent()
	case tcell.KeyEnter, tcell.KeyRight:
		e.enterDirOrFile()

	case tcell.KeyRune:
		switch ev.Rune() {
		case 'q', 'Q':
			return true
		case 'd':
			e.requestDelete()
		case 'n':
			e.startInput("New Directory Name", "mkdir")
		case 'r':
			e.requestRename()
		case 'y':
			e.setClipboard("copy")
		case 'x':
			e.setClipboard("move")
		case 'p':
			e.pasteClipboard()
		case 'e':
			e.startInput("Run Shell Command", "exec")
		case 'h':
			e.showHidden = !e.showHidden
			e.loadFiles()
		case '.':
			e.showHidden = !e.showHidden
			e.loadFiles()
		}
	}
	return false
}

// --- Actions ---

func (e *Explorer) moveSelection(delta int) {
	e.selected += delta
	if e.selected < 0 {
		e.selected = 0
	}
	if e.selected >= len(e.files) {
		e.selected = len(e.files) - 1
	}
}

func (e *Explorer) enterDirOrFile() {
	if e.selected < 0 || e.selected >= len(e.files) {
		return
	}
	file := e.files[e.selected]

	if _, ok := file.(*ParentDir); ok {
		e.goParent()
		return
	}

	if file.IsDir() {
		e.currentPath = filepath.Join(e.currentPath, file.Name())
		e.selected = 0
		e.offset = 0
		e.loadFiles()
	} else {
		// It's a file - Trigger Editor Selection
		e.targetFile = file.Name()
		e.state = StateEditorSelect
		e.editorSelectIdx = 0
	}
}

func (e *Explorer) openFileInEditor(editorCmd, filename string) {
	fullPath := filepath.Join(e.currentPath, filename)
	// We use the shell runner logic to suspend TUI and run editor
	cmdStr := fmt.Sprintf("%s \"%s\"", editorCmd, fullPath)
	e.runShell(cmdStr)
}

func (e *Explorer) goParent() {
	e.currentPath = filepath.Dir(e.currentPath)
	e.selected = 0
	e.offset = 0
	e.loadFiles()
}

func (e *Explorer) requestDelete() {
	if e.selected < 0 || e.selected >= len(e.files) {
		return
	}
	file := e.files[e.selected]
	if _, ok := file.(*ParentDir); ok {
		return
	}

	e.state = StateConfirm
	e.confirmPrompt = fmt.Sprintf("Delete '%s'?", file.Name())
	e.confirmAction = func() {
		path := filepath.Join(e.currentPath, file.Name())
		if err := os.RemoveAll(path); err != nil {
			e.setMessage(fmt.Sprintf("Error deleting: %v", err))
		} else {
			e.setMessage("Deleted: " + file.Name())
			e.loadFiles()
		}
	}
}

func (e *Explorer) setClipboard(action string) {
	if e.selected < 0 || e.selected >= len(e.files) {
		return
	}
	file := e.files[e.selected]
	if _, ok := file.(*ParentDir); ok {
		return
	}

	e.clipboard = filepath.Join(e.currentPath, file.Name())
	e.clipboardAction = action
	verb := "Copied"
	if action == "move" {
		verb = "Cut (Move)"
	}
	e.setMessage(fmt.Sprintf("%s: %s", verb, file.Name()))
}

func (e *Explorer) pasteClipboard() {
	if e.clipboard == "" {
		e.setMessage("Clipboard empty")
		return
	}

	src := e.clipboard
	dst := filepath.Join(e.currentPath, filepath.Base(src))

	if _, err := os.Stat(dst); err == nil {
		e.setMessage("Error: Destination exists")
		return
	}

	var err error
	if e.clipboardAction == "move" {
		err = os.Rename(src, dst)
	} else {
		err = copyRecursive(src, dst)
	}

	if err != nil {
		e.setMessage(fmt.Sprintf("Paste failed: %v", err))
	} else {
		e.setMessage("Paste success")
		if e.clipboardAction == "move" {
			e.clipboard = ""
			e.clipboardAction = ""
		}
		e.loadFiles()
	}
}

func copyRecursive(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyDir(src, dst)
	}
	return copyFile(src, dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func copyDir(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		s := filepath.Join(src, entry.Name())
		d := filepath.Join(dst, entry.Name())
		if err := copyRecursive(s, d); err != nil {
			return err
		}
	}
	return nil
}

// --- Input Handling ---

func (e *Explorer) startInput(prompt, actionType string) {
	e.state = StateInput
	e.inputPrompt = prompt
	e.inputBuffer = ""

	if actionType == "rename" {
		if e.selected >= 0 && e.selected < len(e.files) {
			if _, ok := e.files[e.selected].(*ParentDir); !ok {
				e.inputBuffer = e.files[e.selected].Name()
			}
		}
	}
}

func (e *Explorer) requestRename() {
	if e.selected < 0 || e.selected >= len(e.files) {
		return
	}
	if _, ok := e.files[e.selected].(*ParentDir); ok {
		return
	}
	e.startInput("Rename to:", "rename")
}

func (e *Explorer) processInput() {
	input := strings.TrimSpace(e.inputBuffer)
	if input == "" {
		return
	}

	switch e.inputPrompt {
	case "New Directory Name":
		path := filepath.Join(e.currentPath, input)
		if err := os.Mkdir(path, 0755); err != nil {
			e.setMessage(fmt.Sprintf("Error: %v", err))
		} else {
			e.setMessage("Created: " + input)
			e.loadFiles()
		}
	case "Rename to:":
		oldPath := filepath.Join(e.currentPath, e.files[e.selected].Name())
		newPath := filepath.Join(e.currentPath, input)
		if err := os.Rename(oldPath, newPath); err != nil {
			e.setMessage(fmt.Sprintf("Rename failed: %v", err))
		} else {
			e.setMessage("Renamed to " + input)
			e.loadFiles()
		}
	case "Run Shell Command":
		e.runShell(input)
	default:
		// Handle custom open command
		if strings.HasPrefix(e.inputPrompt, "Open '") {
			// prompt was "Open 'filename' with:"
			e.openFileInEditor(input, e.targetFile)
		}
	}
}

func (e *Explorer) runShell(cmdStr string) {
	e.screen.Fini() // Suspend Tcell
	defer func() {
		e.screen.Init() // Restore Tcell
		e.screen.Sync()
	}()

	fmt.Printf("\n--- Executing System Process ---\n> %s\n\n", cmdStr)

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", cmdStr)
	} else {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		cmd = exec.Command(shell, "-c", cmdStr)
	}

	cmd.Dir = e.currentPath
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	err := cmd.Run()
	if err != nil {
		fmt.Printf("\n[Error]: %v\n", err)
	}

	fmt.Println("\n[Process Complete] Press Enter to return to I AM Term...")
	fmt.Scanln()
	e.loadFiles()
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	explorer, err := NewExplorer()
	if err != nil {
		log.Fatal(err)
	}
	if err := explorer.Run(); err != nil {
		log.Fatal(err)
	}
}