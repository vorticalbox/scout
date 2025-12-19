package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/stopwatch"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"

	"scout/internal/agent"
	"scout/internal/config"
	"scout/internal/llm"
	"scout/internal/orchestrator"
)

type state int

const (
	statePrompt state = iota
	statePlanning
	stateRunning
)

var (
	cAccent = lipgloss.AdaptiveColor{Light: "#2563EB", Dark: "#60A5FA"}
	cGood   = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#34D399"}
	cWarn   = lipgloss.AdaptiveColor{Light: "#A16207", Dark: "#FBBF24"}
	cBad    = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}
	cMuted  = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#9CA3AF"}
)

type styles struct {
	header    lipgloss.Style
	headerDim lipgloss.Style
	footer    lipgloss.Style

	box      lipgloss.Style
	boxTitle lipgloss.Style

	promptBox lipgloss.Style

	planHeader lipgloss.Style
	planDone   lipgloss.Style
	planNow    lipgloss.Style
	planTodo   lipgloss.Style
	planFail   lipgloss.Style

	logDim  lipgloss.Style
	logInfo lipgloss.Style
	logGood lipgloss.Style
	logBad  lipgloss.Style
}

func makeStyles() styles {
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(cMuted).
		Padding(0, 1)

	return styles{
		header: lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("0")).
			Background(cAccent).
			Padding(0, 1),
		headerDim: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#DBEAFE", Dark: "#0B1220"}),
		footer: lipgloss.NewStyle().
			Foreground(cMuted).
			Padding(0, 1),

		box:      box,
		boxTitle: lipgloss.NewStyle().Bold(true).Foreground(cAccent),

		promptBox: box.Copy().BorderForeground(cAccent),

		planHeader: lipgloss.NewStyle().Bold(true),
		planDone:   lipgloss.NewStyle().Foreground(cGood).Bold(true),
		planNow:    lipgloss.NewStyle().Foreground(cWarn).Bold(true),
		planTodo:   lipgloss.NewStyle().Foreground(cMuted),
		planFail:   lipgloss.NewStyle().Foreground(cBad).Bold(true),

		logDim:  lipgloss.NewStyle().Foreground(cMuted),
		logInfo: lipgloss.NewStyle().Foreground(cAccent),
		logGood: lipgloss.NewStyle().Foreground(cGood),
		logBad:  lipgloss.NewStyle().Foreground(cBad),
	}
}

type taskStatus int

const (
	taskPending taskStatus = iota
	taskInProgress
	taskDone
	taskFailed
)

type taskView struct {
	Task   orchestrator.Task
	Status taskStatus
	Output string
}

type model struct {
	cfg         config.Config
	pool        *llm.Pool
	ctx         context.Context
	workDir     string
	orcLabel    string
	runTitle    string
	goalSummary string
	reportPath  string
	lastReport  string
	lastPath    string

	state state
	err   error

	input      textinput.Model
	spin       spinner.Model
	prog       progress.Model
	sw         stopwatch.Model
	view       viewport.Model
	follow     bool
	md         *mdRenderer
	focus      focusTarget
	amode      activityMode
	runCtx     context.Context
	cancel     context.CancelFunc
	replans    int
	replanning bool
	refining   bool
	userGoal   string
	runGoal    string

	plan          orchestrator.Plan
	tasks         []taskView
	results       map[string]string
	final         string
	liveLog       []string
	finalMarkdown string
	eventCh       chan agent.Event

	width  int
	height int
}

type focusTarget int

const (
	focusInput focusTarget = iota
	focusActivity
)

type activityMode int

const (
	activityLive activityMode = iota
	activityFinal
)

const (
	maxReplansPerRun = 3
	maxTotalTasks    = 40
)

type plannedMsg struct {
	plan orchestrator.Plan
}

type summaryMsg struct {
	text string
	err  error
}

type titleMsg struct {
	text string
	err  error
}

type taskDoneMsg struct {
	id     string
	output string
	err    error
}

type agentEventMsg struct {
	ev agent.Event
}

type finalMsg struct {
	text string
	err  error
}

type expandedMsg struct {
	tasks []orchestrator.Task
	err   error
}

func (m *model) expandBudget() int {
	remainingTotal := maxTotalTasks - len(m.plan.Tasks)
	if remainingTotal <= 0 {
		return 0
	}

	replanIndex := m.replans - 1
	if replanIndex < 0 {
		replanIndex = 0
	}
	// Diminishing budget: allow fewer new tasks each replan to prevent "helpful but infinite" behavior.
	budget := 8 >> min(replanIndex, 3)
	if budget < 1 {
		budget = 1
	}
	if budget > remainingTotal {
		budget = remainingTotal
	}
	return budget
}

func NewModel(cfg config.Config, pool *llm.Pool, ctx context.Context) tea.Model {
	wd, _ := os.Getwd()

	ti := textinput.New()
	ti.Placeholder = "What do you want to do?"
	ti.Focus()
	ti.CharLimit = 10_000
	ti.Width = 80

	sp := spinner.New()
	sp.Spinner = spinner.Dot

	pb := progress.New(progress.WithDefaultGradient(), progress.WithoutPercentage())

	vp := viewport.New(0, 0)
	vp.YPosition = 0

	return &model{
		cfg:     cfg,
		pool:    pool,
		ctx:     ctx,
		workDir: wd,
		state:   statePrompt,
		input:   ti,
		spin:    sp,
		prog:    pb,
		sw:      stopwatch.New(),
		view:    vp,
		follow:  true,
		md:      newMDRenderer(),
		focus:   focusInput,
		amode:   activityLive,
		eventCh: make(chan agent.Event, 256),
		results: map[string]string{},
	}
}

func (m *model) computeOrchestratorLabel() string {
	orc, err := m.cfg.ResolveOrchestrator()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(orc.Model)
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, m.spin.Tick, m.listenAgentEventsCmd())
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.refreshViewport()
		return m, nil
	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if msg.Type == tea.KeyCtrlX || msg.String() == "ctrl+x" {
			if m.state != statePrompt {
				m.cancelRun()
			}
			return m, nil
		}
		switch msg.String() {
		case "q", "esc":
			return m, tea.Quit
		case "tab":
			m.toggleFocus()
			return m, nil
		}

		if m.focus == focusActivity {
			switch msg.String() {
			case "up", "down", "pgup", "pgdown", "home", "end":
				var cmd tea.Cmd
				m.view, cmd = m.view.Update(msg)
				switch msg.String() {
				case "up", "pgup", "home":
					m.follow = false
				case "end":
					m.follow = true
					m.view.GotoBottom()
				case "down", "pgdown":
					m.follow = m.view.AtBottom()
				}
				return m, cmd
			default:
				return m, nil
			}
		}

		switch msg.String() {
		case "pgup", "pgdown", "home", "end":
			var cmd tea.Cmd
			m.view, cmd = m.view.Update(msg)
			switch msg.String() {
			case "pgup", "home":
				m.follow = false
			case "end":
				m.follow = true
				m.view.GotoBottom()
			}
			return m, cmd
		}
		switch m.state {
		case statePrompt:
			switch msg.Type {
			case tea.KeyEnter:
				raw := strings.TrimSpace(m.input.Value())
				if raw == "" {
					return m, nil
				}

				userGoal, runGoal, refining := m.prepareRunGoals(raw)
				if userGoal == "" {
					return m, nil
				}
				m.refining = refining
				m.userGoal = userGoal
				m.runGoal = runGoal
				m.input.SetValue(userGoal)

				// New run: always show live activity while planning/running.
				// Keep the previous report in memory for refinement context, but don't pin
				// the viewport to it during execution.
				m.amode = activityLive
				if !m.refining {
					m.finalMarkdown = ""
				}
				m.liveLog = nil
				m.runTitle = ""
				m.goalSummary = ""
				m.follow = true
				m.view.GotoTop()
				if m.cancel != nil {
					m.cancel()
				}
				m.runCtx, m.cancel = context.WithCancel(m.ctx)
				m.prog = progress.New(progress.WithDefaultGradient(), progress.WithoutPercentage())
				m.sw = stopwatch.New()
				m.replans = 0
				m.replanning = false
				m.orcLabel = m.computeOrchestratorLabel()
				m.state = statePlanning
				if m.orcLabel != "" {
					m.appendLive(fmt.Sprintf("Planning with %s…", m.orcLabel))
				} else {
					m.appendLive("Planning…")
				}
				return m, tea.Batch(m.spin.Tick, m.planCmd(m.runGoal), m.summaryCmd(m.userGoal), m.titleCmd(m.userGoal), m.sw.Start())
			default:
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				return m, cmd
			}
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case progress.FrameMsg:
		var cmd tea.Cmd
		pm, cmd := m.prog.Update(msg)
		m.prog = pm.(progress.Model)
		return m, cmd
	case stopwatch.TickMsg, stopwatch.StartStopMsg, stopwatch.ResetMsg:
		var cmd tea.Cmd
		m.sw, cmd = m.sw.Update(msg)
		return m, cmd
	case plannedMsg:
		if m.state != statePlanning {
			return m, nil
		}
		m.plan = msg.plan
		m.tasks = make([]taskView, 0, len(m.plan.Tasks))
		for _, t := range m.plan.Tasks {
			m.tasks = append(m.tasks, taskView{Task: t, Status: taskPending})
		}
		m.results = map[string]string{}
		m.state = stateRunning
		return m, tea.Batch(m.spin.Tick, m.scheduleCmd(), m.prog.SetPercent(m.progressPercent()))
	case summaryMsg:
		if msg.err == nil {
			raw := msg.text
			m.goalSummary = strings.TrimSpace(raw)
			if debugTUIEnabled() {
				st := makeStyles()
				m.appendLive(st.logDim.Render(fmt.Sprintf("debug summary raw: %q", truncateForDebug(raw, 240))))
			}
		}
		return m, nil
	case titleMsg:
		if msg.err == nil {
			raw := msg.text
			m.runTitle = sanitizeRunTitle(raw)
			if debugTUIEnabled() {
				st := makeStyles()
				m.appendLive(st.logDim.Render(fmt.Sprintf("debug title raw: %q", truncateForDebug(raw, 240))))
				m.appendLive(st.logDim.Render(fmt.Sprintf("debug title used: %q", m.runTitle)))
			}
		}
		return m, nil
	case taskDoneMsg:
		if m.state != stateRunning {
			return m, nil
		}
		for i := range m.tasks {
			if m.tasks[i].Task.ID == msg.id {
				if msg.err != nil {
					m.tasks[i].Status = taskFailed
					m.tasks[i].Output = msg.err.Error()
					m.appendLive(fmt.Sprintf("Task %s failed.", msg.id))
					if m.cancel != nil {
						m.cancel()
					}
					m.finalMarkdown = fmt.Sprintf("## Error\n\nTask `%s` failed:\n\n```\n%s\n```\n", msg.id, msg.err.Error())
					m.amode = activityFinal
					m.follow = false
					m.refreshViewport()
					m.view.GotoTop()
					m.resetToPrompt()
					return m, nil
				}
				m.tasks[i].Status = taskDone
				m.tasks[i].Output = msg.output
				m.results[msg.id] = msg.output
				m.appendLive(fmt.Sprintf("Task %s done.", msg.id))
				break
			}
		}
		var progCmd tea.Cmd = m.prog.SetPercent(m.progressPercent())
		if m.allTasksFinished() {
			// Before final synthesis, allow the orchestrator to append more tasks based on what we found.
			if !m.replanning {
				// Safety limits to prevent runaway.
				if m.replans >= maxReplansPerRun || len(m.plan.Tasks) >= maxTotalTasks {
					m.appendLive("Replan/task limit reached; synthesizing final response…")
					m.state = statePlanning
					return m, tea.Batch(m.spin.Tick, m.finalCmd(), progCmd)
				}
				m.replanning = true
				m.replans++
				m.state = statePlanning
				budget := m.expandBudget()
				if m.orcLabel != "" {
					m.appendLive(fmt.Sprintf("Replanning (%d/%d, max +%d tasks) with %s…", m.replans, maxReplansPerRun, budget, m.orcLabel))
				} else {
					m.appendLive(fmt.Sprintf("Replanning (%d/%d, max +%d tasks)…", m.replans, maxReplansPerRun, budget))
				}
				return m, tea.Batch(m.spin.Tick, m.expandCmd(), progCmd)
			}
		}
		return m, tea.Batch(m.spin.Tick, m.scheduleCmd(), progCmd)
	case expandedMsg:
		if m.state != statePlanning || !m.replanning {
			return m, nil
		}
		m.replanning = false
		if msg.err != nil {
			m.appendLive(fmt.Sprintf("Replanning failed (%v). Continuing to final synthesis…", msg.err))
			m.state = statePlanning
			return m, tea.Batch(m.spin.Tick, m.finalCmd())
		}

		if len(msg.tasks) == 0 {
			m.state = statePlanning
			if m.orcLabel != "" {
				m.appendLive(fmt.Sprintf("Synthesizing final response with %s…", m.orcLabel))
			} else {
				m.appendLive("Synthesizing final response…")
			}
			return m, tea.Batch(m.spin.Tick, m.finalCmd())
		}

		m.appendLive(fmt.Sprintf("Added %d task(s).", len(msg.tasks)))
		for _, t := range msg.tasks {
			label := fmt.Sprintf("%s/%s", t.Agent.Provider, t.Agent.Model)
			if strings.TrimSpace(t.Agent.BaseURL) != "" {
				label += " @" + strings.TrimSpace(t.Agent.BaseURL)
			}
			m.appendLive(fmt.Sprintf("+ %s: %s (%s)", t.ID, t.Summary, label))
		}

		for _, t := range msg.tasks {
			m.plan.Tasks = append(m.plan.Tasks, t)
			m.tasks = append(m.tasks, taskView{Task: t, Status: taskPending})
		}
		m.state = stateRunning
		return m, tea.Batch(m.spin.Tick, m.scheduleCmd(), m.prog.SetPercent(m.progressPercent()))
	case finalMsg:
		if m.state != statePlanning {
			return m, nil
		}
		if msg.err != nil {
			m.finalMarkdown = fmt.Sprintf("## Error\n\nFinal synthesis failed:\n\n```\n%s\n```\n", msg.err.Error())
			m.amode = activityFinal
			m.follow = false
			m.refreshViewport()
			m.view.GotoTop()
			m.focus = focusActivity
			m.input.Blur()
			m.resetToPrompt()
			return m, nil
		}
		m.final = msg.text
		if strings.TrimSpace(msg.text) != "" {
			m.finalMarkdown = sanitizeMarkdownOutput(msg.text)
			m.amode = activityFinal
			m.follow = false
			m.refreshViewport()
			m.view.GotoTop()
			m.focus = focusActivity
			m.input.Blur()

			if p, err := m.saveFinalReport(m.finalMarkdown); err == nil && strings.TrimSpace(p) != "" {
				m.reportPath = p
				m.lastPath = p
				m.appendLive(fmt.Sprintf("Saved report to %s", p))
			} else if err != nil {
				m.appendLive(fmt.Sprintf("Report save failed: %v", err))
			}
			m.lastReport = m.finalMarkdown
		}
		m.resetToPrompt()
		return m, nil
	case agentEventMsg:
		if m.state == statePrompt {
			return m, m.listenAgentEventsCmd()
		}
		// Show tool/agent chatter while working, but hide it once we switch to final output.
		if m.amode == activityLive {
			st := makeStyles()
			switch msg.ev.Kind {
			case agent.EventLLMRequest:
				m.appendLive(st.logDim.Render(fmt.Sprintf("%s agent %s: %s", withTaskPrefix(msg.ev.TaskID), msg.ev.TaskModel, msg.ev.Message)))
			case agent.EventLLMResponse:
				m.appendLive(st.logDim.Render(fmt.Sprintf("%s agent %s: %s", withTaskPrefix(msg.ev.TaskID), msg.ev.TaskModel, msg.ev.Message)))
			case agent.EventToolCall:
				m.appendLive(formatToolCall(st, msg.ev.ToolName, msg.ev.ToolArguments, msg.ev.TaskID))
			case agent.EventToolResult:
				m.appendLive(formatToolResult(st, msg.ev.ToolName, msg.ev.ToolBytes, msg.ev.ToolError, msg.ev.TaskID))
			default:
				if strings.TrimSpace(msg.ev.Message) != "" {
					m.appendLive(st.logDim.Render(msg.ev.Message))
				}
			}
		}
		return m, m.listenAgentEventsCmd()
	}
	return m, nil
}

func (m *model) View() string {
	st := makeStyles()
	if m.width == 0 || m.height == 0 {
		return ""
	}

	// Rendering to the full terminal width can cause some terminals to soft-wrap
	// the last column, making the right border appear cut off. Keep a small
	// safety margin.
	w := max(0, m.width-2)

	stateLabel := "PROMPT"
	stateChip := lipgloss.NewStyle().Bold(true).Foreground(cMuted).Render(stateLabel)
	switch m.state {
	case statePlanning:
		stateLabel = "PLANNING"
		stateChip = lipgloss.NewStyle().Bold(true).Foreground(cWarn).Render(m.spin.View() + " " + stateLabel)
	case stateRunning:
		stateLabel = "RUNNING"
		stateChip = lipgloss.NewStyle().Bold(true).Foreground(cWarn).Render(m.spin.View() + " " + stateLabel)
	}

	leftHeader := st.header.Render("scout")
	focusLabel := "goal"
	if m.focus == focusActivity {
		focusLabel = "activity"
	}
	orcLabel := strings.TrimSpace(m.orcLabel)
	if orcLabel == "" {
		orcLabel = m.computeOrchestratorLabel()
	}
	if orcLabel == "" {
		orcLabel = "unknown"
	}
	rightHeader := st.headerDim.Render(fmt.Sprintf("orc: %s  •  %s  •  focus: %s", orcLabel, stateChip, focusLabel))
	header := lipgloss.JoinHorizontal(
		lipgloss.Top,
		leftHeader,
		lipgloss.NewStyle().Width(max(0, w-lipgloss.Width(leftHeader))).Align(lipgloss.Right).Render(rightHeader),
	)

	help := st.footer.Render("tab: switch pane  •  ↑/↓: scroll (activity)  •  pgup/pgdn: scroll  •  end: follow  •  enter: run  •  ctrl+x: cancel  •  q/esc: quit")

	promptOrStatus := ""
	switch m.state {
	case statePrompt:
		m.input.Width = max(10, w-6)
		promptContent := st.boxTitle.Render("Goal") + "\n" + m.input.View()
		promptStyle := st.promptBox
		if m.focus != focusInput {
			promptStyle = st.box
		}
		promptOrStatus = promptStyle.Width(w).Render(promptContent)
	case statePlanning:
		m.prog.Width = max(10, w-4)
		modelLine := "Planning…"
		if strings.TrimSpace(m.orcLabel) != "" {
			modelLine = fmt.Sprintf("Planning with %s…", strings.TrimSpace(m.orcLabel))
		}
		summaryLine := ""
		if strings.TrimSpace(m.goalSummary) != "" {
			summaryLine = "\n" + st.logDim.Render("Request: "+strings.TrimSpace(m.goalSummary))
		}
		// While planning/replanning/synthesizing, progress is not meaningful (tasks may not exist yet),
		// so keep the bar at 0 and use the spinner + elapsed time instead.
		status := fmt.Sprintf("%s %s (elapsed %s)%s\n%s", m.spin.View(), modelLine, formatElapsed(m.sw.Elapsed()), summaryLine, m.prog.ViewAs(0))
		promptOrStatus = st.box.Width(w).Render(st.boxTitle.Render("Status") + "\n" + status)
	case stateRunning:
		m.prog.Width = max(10, w-4)
		done, total, running := m.taskCounts()
		status := fmt.Sprintf("%s Running… (%d/%d done", m.spin.View(), done, total)
		if running > 0 {
			status += fmt.Sprintf(", %d running", running)
		}
		summaryLine := ""
		if strings.TrimSpace(m.goalSummary) != "" {
			summaryLine = "\n" + st.logDim.Render("Request: "+strings.TrimSpace(m.goalSummary))
		}
		status += fmt.Sprintf(", elapsed %s)%s\n%s", formatElapsed(m.sw.Elapsed()), summaryLine, m.prog.ViewAs(m.progressPercent()))
		promptOrStatus = st.box.Width(w).Render(st.boxTitle.Render("Status") + "\n" + status)
	}

	// Layout: plan + activity either side-by-side (wide) or stacked (narrow).
	availableH := m.height - lipgloss.Height(header) - lipgloss.Height(promptOrStatus) - lipgloss.Height(help) - 3
	availableH = max(6, availableH)

	hasPlan := len(m.tasks) > 0
	sideBySide := hasPlan && w >= 100
	gap := 1

	planTitle := "Plan"
	if strings.TrimSpace(m.runTitle) != "" {
		planTitle = "Plan: " + strings.TrimSpace(m.runTitle)
	}

	var body string
	if sideBySide {
		planW := min(44, w/3)
		logW := max(20, w-planW-gap)
		planBox := ""
		if hasPlan {
			planInnerW := max(1, planW-4)        // border + padding
			planInnerH := max(1, availableH-2)   // border only (padding is vertical 0)
			planMaxLines := max(1, planInnerH-1) // title line takes 1 row
			planBox = st.box.Width(planW).Height(availableH).Render(st.boxTitle.Render(planTitle) + "\n" + m.renderPlan(st, planMaxLines, planInnerW))
		} else {
			planBox = st.box.Width(planW).Height(availableH).Render(st.boxTitle.Render(planTitle) + "\n" + lipgloss.NewStyle().Foreground(cMuted).Render("No plan yet."))
		}

		logInnerW := max(1, logW-4)       // border + padding
		logInnerH := max(1, availableH-2) // border only (viewport handles wrapping)
		m.view.Width = logInnerW
		m.view.Height = logInnerH
		m.refreshViewport()

		logStyle := st.box
		if m.focus == focusActivity {
			logStyle = st.box.Copy().BorderForeground(cAccent)
		}
		logBox := logStyle.Width(logW).Height(availableH).Render(st.boxTitle.Render("Activity") + "\n" + m.view.View())
		logBox = lipgloss.NewStyle().MarginLeft(gap).Render(logBox)
		body = lipgloss.JoinHorizontal(lipgloss.Top, planBox, logBox)
	} else {
		planH := 0
		if hasPlan {
			planH = min(10, max(6, availableH/3))
		}

		var planBox string
		if hasPlan {
			planInnerW := max(1, w-4)
			planInnerH := max(1, planH-2)
			planMaxLines := max(1, planInnerH-1)
			planBox = st.box.Width(w).Height(planH).Render(st.boxTitle.Render(planTitle) + "\n" + m.renderPlan(st, planMaxLines, planInnerW))
		}

		logH := availableH
		if hasPlan {
			logH = max(3, availableH-planH-gap)
		}

		logInnerW := max(1, w-4)
		logInnerH := max(1, logH-2)
		m.view.Width = logInnerW
		m.view.Height = logInnerH
		m.refreshViewport()

		logStyle := st.box
		if m.focus == focusActivity {
			logStyle = st.box.Copy().BorderForeground(cAccent)
		}
		logBox := logStyle.Width(w).Height(logH).Render(st.boxTitle.Render("Activity") + "\n" + m.view.View())
		if hasPlan {
			body = planBox + "\n" + strings.Repeat("\n", gap) + logBox
		} else {
			body = logBox
		}
	}

	// Chat/status box lives at the bottom.
	return header + "\n\n" + body + "\n\n" + promptOrStatus + "\n\n" + help
}

func (m *model) renderPlan(st styles, maxLines int, maxWidth int) string {
	// Keep the plan readable even with lots of tasks by rendering a window
	// around the current task.
	if maxLines <= 0 {
		maxLines = 8
	}
	if maxWidth <= 0 {
		maxWidth = 40
	}
	return m.renderPlanWindow(st, maxLines, maxWidth)
}

func (m *model) renderPlanWindow(st styles, maxLines int, maxWidth int) string {
	if maxLines <= 0 {
		maxLines = 12
	}
	n := len(m.tasks)
	if n == 0 {
		return ""
	}
	if n <= maxLines {
		return m.renderPlanRange(st, 0, n, false, false, maxWidth)
	}

	anchor := 0
	for i := range m.tasks {
		if m.tasks[i].Status == taskInProgress {
			anchor = i
			break
		}
	}
	if anchor == 0 {
		for i := range m.tasks {
			if m.tasks[i].Status == taskPending {
				anchor = i
				break
			}
		}
	}

	start := anchor - (maxLines / 2)
	if start < 0 {
		start = 0
	}
	end := start + maxLines
	if end > n {
		end = n
		start = max(0, end-maxLines)
	}

	showAbove := start > 0
	showBelow := end < n
	return m.renderPlanRange(st, start, end, showAbove, showBelow, maxWidth)
}

func (m *model) renderPlanRange(st styles, start, end int, showAbove, showBelow bool, maxWidth int) string {
	if maxWidth <= 0 {
		maxWidth = 40
	}

	var lines []string

	if showAbove {
		lines = append(lines, st.planTodo.Render(ansi.Truncate(fmt.Sprintf("… %d more above", start), maxWidth, "…")))
	}

	for i := start; i < end; i++ {
		prefix := "□"
		prefixStyle := st.planTodo
		switch m.tasks[i].Status {
		case taskDone:
			prefix = "✔"
			prefixStyle = st.planDone
		case taskInProgress:
			prefix = "▸"
			prefixStyle = st.planNow
		case taskFailed:
			prefix = "✖"
			prefixStyle = st.planFail
		}

		// Prefix is "<glyph> " (2 cells). Keep the summary single-line and truncated so
		// it doesn't wrap and blow up the layout.
		summary := strings.Join(strings.Fields(m.tasks[i].Task.Summary), " ")
		summaryAvail := max(0, maxWidth-2)
		if summaryAvail > 0 {
			summary = ansi.Truncate(summary, summaryAvail, "…")
		} else {
			summary = ""
		}

		lines = append(lines, prefixStyle.Render(prefix)+" "+summary)
	}

	if showBelow {
		lines = append(lines, st.planTodo.Render(ansi.Truncate(fmt.Sprintf("… %d more below", len(m.tasks)-end), maxWidth, "…")))
	}

	return strings.Join(lines, "\n")
}

func (m *model) planCmd(goal string) tea.Cmd {
	return func() tea.Msg {
		orc, err := m.cfg.ResolveOrchestrator()
		if err != nil {
			return finalMsg{err: err}
		}
		c, err := m.pool.Get(orc.Provider, orc.BaseURL)
		if err != nil {
			return finalMsg{err: err}
		}

		agents := make([]orchestrator.AgentOption, 0, len(m.cfg.Agents))
		for _, a := range m.cfg.Agents {
			agents = append(agents, orchestrator.AgentOption{
				Provider: a.Provider,
				Model:    a.Model,
				BaseURL:  a.BaseURL,
				Tier:     a.Tier,
				Roles:    a.Roles,
			})
		}

		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}
		plan, err := orchestrator.MakePlan(ctx, c, orc.Model, agents, goal)
		if err != nil {
			return finalMsg{err: err}
		}
		return plannedMsg{plan: plan}
	}
}

func (m *model) summaryCmd(goal string) tea.Cmd {
	return func() tea.Msg {
		a, err := m.cfg.ResolveByRole("summary")
		if err != nil {
			return summaryMsg{err: err}
		}
		c, err := m.pool.Get(a.Provider, a.BaseURL)
		if err != nil {
			return summaryMsg{err: err}
		}
		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}
		resp, err := c.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
			Model: shared.ChatModel(a.Model),
			Messages: []openai.ChatCompletionMessageParamUnion{
				openai.SystemMessage("Write a very short summary of the user's request for a status line. Return plain text only, no quotes, no markdown. Max ~90 characters."),
				openai.UserMessage(strings.TrimSpace(goal)),
			},
		})
		if err != nil {
			return summaryMsg{err: err}
		}
		if len(resp.Choices) == 0 {
			return summaryMsg{err: fmt.Errorf("summary returned no choices")}
		}
		return summaryMsg{text: strings.TrimSpace(resp.Choices[0].Message.Content)}
	}
}

func (m *model) titleCmd(goal string) tea.Cmd {
	return func() tea.Msg {
		a, err := m.cfg.ResolveByRole("title")
		if err != nil {
			return titleMsg{err: err}
		}
		c, err := m.pool.Get(a.Provider, a.BaseURL)
		if err != nil {
			return titleMsg{err: err}
		}
		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}
		resp, err := c.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
			Model: shared.ChatModel(a.Model),
			Messages: []openai.ChatCompletionMessageParamUnion{
				openai.SystemMessage("Generate a short title for the user's request. 2-6 words. Title Case. No quotes. No markdown. No trailing punctuation."),
				openai.UserMessage(strings.TrimSpace(goal)),
			},
		})
		if err != nil {
			return titleMsg{err: err}
		}
		if len(resp.Choices) == 0 {
			return titleMsg{err: fmt.Errorf("title returned no choices")}
		}
		return titleMsg{text: strings.TrimSpace(resp.Choices[0].Message.Content)}
	}
}

func (m *model) saveFinalReport(md string) (string, error) {
	md = strings.TrimSpace(md)
	if md == "" {
		return "", nil
	}

	dir := strings.TrimSpace(m.cfg.ReportsDir)
	if dir == "" {
		dir = "reports"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create reports dir: %w", err)
	}

	base := sanitizeReportFilename(m.runTitle)
	if base == "" {
		base = "report-" + time.Now().Format("20060102-150405")
	}

	path := filepath.Join(dir, base+".md")
	// Avoid overwriting existing files.
	for i := 2; i <= 1000; i++ {
		if _, err := os.Stat(path); err != nil {
			if os.IsNotExist(err) {
				break
			}
			return "", fmt.Errorf("stat report: %w", err)
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%d.md", base, i))
	}

	if err := os.WriteFile(path, []byte(md+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write report: %w", err)
	}
	return path, nil
}

func sanitizeReportFilename(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	title = strings.ToLower(title)

	var b strings.Builder
	b.Grow(len(title))
	lastDash := false
	for _, r := range title {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
			lastDash = false
		case r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == ' ' || r == '-' || r == '_' || r == '.':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		default:
			// drop
		}
		if b.Len() >= 80 {
			break
		}
	}

	s := strings.Trim(b.String(), "-")
	if s == "" {
		return ""
	}
	return s
}

func (m *model) expandCmd() tea.Cmd {
	return func() tea.Msg {
		orc, err := m.cfg.ResolveOrchestrator()
		if err != nil {
			return expandedMsg{err: err}
		}
		c, err := m.pool.Get(orc.Provider, orc.BaseURL)
		if err != nil {
			return expandedMsg{err: err}
		}

		agents := make([]orchestrator.AgentOption, 0, len(m.cfg.Agents))
		for _, a := range m.cfg.Agents {
			agents = append(agents, orchestrator.AgentOption{
				Provider: a.Provider,
				Model:    a.Model,
				BaseURL:  a.BaseURL,
				Tier:     a.Tier,
				Roles:    a.Roles,
			})
		}

		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}

		budget := m.expandBudget()
		if budget <= 0 {
			return expandedMsg{tasks: nil}
		}

		tasks, err := orchestrator.ExpandPlan(ctx, c, orc.Model, agents, m.runGoal, m.plan, m.results, budget)
		if err != nil {
			return expandedMsg{err: err}
		}
		return expandedMsg{tasks: tasks}
	}
}

func (m *model) listenAgentEventsCmd() tea.Cmd {
	return func() tea.Msg {
		ev := <-m.eventCh
		return agentEventMsg{ev: ev}
	}
}

func (m *model) finalCmd() tea.Cmd {
	return func() tea.Msg {
		orc, err := m.cfg.ResolveOrchestrator()
		if err != nil {
			return finalMsg{err: err}
		}
		c, err := m.pool.Get(orc.Provider, orc.BaseURL)
		if err != nil {
			return finalMsg{err: err}
		}

		goal := strings.TrimSpace(m.userGoal)

		var b strings.Builder
		if m.refining && strings.TrimSpace(m.lastReport) != "" {
			b.WriteString("You are the orchestrator. Produce a revised full report in Markdown by refining the previous report per the user's follow-up.\n\n")
			b.WriteString("User follow-up:\n")
			b.WriteString(goal)
			b.WriteString("\n\nPrevious report to refine (Markdown):\n")
			b.WriteString(truncateForContext(m.lastReport, 12_000))
			if strings.TrimSpace(m.lastPath) != "" {
				b.WriteString("\n\nPrevious report path:\n")
				b.WriteString(strings.TrimSpace(m.lastPath))
			}
		} else {
			b.WriteString("You are the orchestrator. Synthesize a final answer for the user.\n\n")
			b.WriteString("User goal:\n")
			b.WriteString(goal)
		}
		b.WriteString("\n\nTask outputs:\n")
		for _, t := range m.plan.Tasks {
			out := strings.TrimSpace(m.results[t.ID])
			if out == "" {
				continue
			}
			out = truncateForContext(out, 12_000)
			b.WriteString(fmt.Sprintf("- %s (%s):\n%s\n\n", t.ID, t.Summary, out))
		}
		b.WriteString("Return a concise final response in GitHub-flavored Markdown.\n")
		b.WriteString("If you include tables, they must be valid GFM tables with a header row and separator row.\n")
		b.WriteString("Do not wrap the entire response in a Markdown code fence.\n")
		b.WriteString("Do not ask clarifying questions. If anything is ambiguous, choose reasonable defaults and state assumptions briefly.\n")

		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}
		resp, err := c.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
			Model: shared.ChatModel(orc.Model),
			Messages: []openai.ChatCompletionMessageParamUnion{
				openai.SystemMessage("You are an orchestrator model. Combine results. Respond in GitHub-flavored Markdown. Do not ask clarifying questions; make reasonable assumptions, state them briefly, and provide a complete answer. Do not include internal planning, checklists, or task lists."),
				openai.UserMessage(b.String()),
			},
		})
		if err != nil {
			return finalMsg{err: err}
		}
		if len(resp.Choices) == 0 {
			return finalMsg{err: fmt.Errorf("final synthesis returned no choices")}
		}
		return finalMsg{text: strings.TrimSpace(resp.Choices[0].Message.Content)}
	}
}

func (m *model) appendLog(s string) {
	// Deprecated: activity pane is output-only; use appendMarkdown.
}

func (m *model) appendLive(s string) {
	s = strings.TrimRight(s, "\n")
	if strings.TrimSpace(s) == "" {
		return
	}
	m.liveLog = append(m.liveLog, s)
	m.refreshViewport()
	if m.follow {
		m.view.GotoBottom()
	}
}

func (m *model) resetToPrompt() {
	m.state = statePrompt
	m.err = nil
	m.plan = orchestrator.Plan{}
	m.tasks = nil
	m.results = map[string]string{}
	m.final = ""
	m.refining = false
	m.userGoal = ""
	m.runGoal = ""
	m.input.SetValue("")
	m.sw = stopwatch.New()
	if m.focus == focusInput {
		m.input.Focus()
	} else {
		m.input.Blur()
	}
}

func (m *model) prepareRunGoals(raw string) (userGoal string, runGoal string, refining bool) {
	userGoal = strings.TrimSpace(raw)
	if userGoal == "" {
		return "", "", false
	}

	if strings.HasPrefix(strings.ToLower(userGoal), "/new") {
		userGoal = strings.TrimSpace(strings.TrimPrefix(userGoal, "/new"))
		return userGoal, userGoal, false
	}
	if strings.HasPrefix(strings.ToLower(userGoal), "new:") {
		userGoal = strings.TrimSpace(strings.TrimPrefix(userGoal, "new:"))
		return userGoal, userGoal, false
	}

	prev := strings.TrimSpace(m.lastReport)
	if prev == "" {
		return userGoal, userGoal, false
	}
	prev = truncateForContext(prev, 12_000)

	var b strings.Builder
	b.WriteString("Follow-up instruction:\n")
	b.WriteString(userGoal)
	b.WriteString("\n\nPrevious report to refine (Markdown):\n")
	b.WriteString(prev)
	if strings.TrimSpace(m.lastPath) != "" {
		b.WriteString("\n\nPrevious report path:\n")
		b.WriteString(strings.TrimSpace(m.lastPath))
	}
	return userGoal, b.String(), true
}

func truncateForContext(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func sanitizeRunTitle(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	// Keep strictly single-line; if the model returns extra text separated by newlines,
	// only the first line should be used for the UI header.
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}

	s = strings.TrimSpace(strings.TrimPrefix(s, "Plan:"))
	s = strings.TrimSpace(strings.TrimPrefix(s, "Title:"))

	// Hard bound: the title prompt asks for 2-6 words, but enforce something close
	// so a verbose response doesn't expand the header area.
	words := strings.Fields(s)
	if len(words) == 0 {
		return ""
	}
	const maxWords = 8
	if len(words) > maxWords {
		words = words[:maxWords]
	}
	return strings.Join(words, " ")
}

func debugTUIEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SCOUT_DEBUG_TUI")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func truncateForDebug(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if maxRunes <= 0 {
		return ""
	}
	// Keep it simple and stable for logs; operate on runes to avoid breaking UTF-8.
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func (m *model) cancelRun() {
	if m.cancel != nil {
		m.cancel()
	}
	m.runCtx = nil
	m.cancel = nil
	m.replanning = false
	m.appendLive("Canceled current run.")
	m.prog = progress.New(progress.WithDefaultGradient(), progress.WithoutPercentage())
	m.sw = stopwatch.New()
	m.amode = activityLive
	m.follow = true
	m.state = statePrompt
	m.err = nil
	m.plan = orchestrator.Plan{}
	m.tasks = nil
	m.results = map[string]string{}
	m.final = ""
	m.focus = focusInput
	m.input.Focus()
}

func (m *model) refreshViewport() {
	if m.md == nil || m.view.Width <= 0 {
		return
	}

	switch m.amode {
	case activityFinal:
		if strings.TrimSpace(m.finalMarkdown) == "" {
			m.view.SetContent("")
			return
		}
		out := m.md.Render(m.finalMarkdown, m.view.Width)
		m.view.SetContent(strings.TrimRight(out, "\n"))
	default:
		content := strings.Join(m.liveLog, "\n")
		content = ansi.Hardwrap(content, m.view.Width, false)
		m.view.SetContent(strings.TrimRight(content, "\n"))
	}
}

func (m *model) taskCounts() (done, total, running int) {
	total = len(m.tasks)
	for _, t := range m.tasks {
		switch t.Status {
		case taskDone:
			done++
		case taskInProgress:
			running++
		}
	}
	return done, total, running
}

func (m *model) progressPercent() float64 {
	if len(m.tasks) == 0 {
		return 0
	}
	done, total, _ := m.taskCounts()
	if total == 0 {
		return 0
	}
	// Show completion only (not "in progress") so 0/N stays at 0%.
	return float64(done) / float64(total)
}

func formatElapsed(d time.Duration) string {
	totalSeconds := int(d.Round(time.Second).Seconds())
	if totalSeconds < 0 {
		totalSeconds = 0
	}
	h := totalSeconds / 3600
	m := (totalSeconds % 3600) / 60
	s := totalSeconds % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func (m *model) toggleFocus() {
	if m.state != statePrompt {
		return
	}
	if m.focus == focusInput {
		m.focus = focusActivity
		m.input.Blur()
	} else {
		m.focus = focusInput
		m.input.Focus()
	}
}

func (m *model) scheduleCmd() tea.Cmd {
	const maxConcurrent = 3

	running := 0
	for i := range m.tasks {
		if m.tasks[i].Status == taskInProgress {
			running++
		}
	}
	if running >= maxConcurrent {
		return nil
	}

	var cmds []tea.Cmd
	for i := range m.tasks {
		if running >= maxConcurrent {
			break
		}
		if m.tasks[i].Status != taskPending {
			continue
		}
		if !m.depsSatisfied(m.tasks[i].Task.DependsOn) {
			continue
		}

		m.tasks[i].Status = taskInProgress
		cmds = append(cmds, m.runTaskCmd(m.tasks[i].Task))
		running++
	}
	if len(cmds) == 0 {
		return nil
	}
	cmds = append(cmds, m.prog.SetPercent(m.progressPercent()))
	return tea.Batch(cmds...)
}

func (m *model) runTaskCmd(t orchestrator.Task) tea.Cmd {
	label := fmt.Sprintf("%s/%s", t.Agent.Provider, t.Agent.Model)
	if strings.TrimSpace(t.Agent.BaseURL) != "" {
		label += " @" + strings.TrimSpace(t.Agent.BaseURL)
	}
	m.appendLive(fmt.Sprintf("Running %s with %s…", t.ID, label))

	return func() tea.Msg {
		ctx := m.ctx
		if m.runCtx != nil {
			ctx = m.runCtx
		}

		c, err := m.pool.Get(t.Agent.Provider, t.Agent.BaseURL)
		if err != nil {
			return taskDoneMsg{id: t.ID, err: err}
		}

		prior := maps.Clone(m.results)
		if m.refining && strings.TrimSpace(m.lastReport) != "" {
			prior["previous_report"] = truncateForContext(m.lastReport, 12_000)
			if strings.TrimSpace(m.lastPath) != "" {
				prior["previous_report_path"] = strings.TrimSpace(m.lastPath)
			}
		}
		res, err := agent.RunTask(ctx, c, t.Agent.Model, m.workDir, m.runGoal, t.Prompt, prior, m.cfg.JinaToken, func(ev agent.Event) {
			ev.TaskID = t.ID
			select {
			case m.eventCh <- ev:
			default:
			}
		})
		return taskDoneMsg{id: t.ID, output: res.Text, err: err}
	}
}

func (m *model) depsSatisfied(dependsOn []string) bool {
	if len(dependsOn) == 0 {
		return true
	}
	for _, dep := range dependsOn {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		if _, ok := m.results[dep]; !ok {
			return false
		}
	}
	return true
}

func (m *model) allTasksFinished() bool {
	if len(m.tasks) == 0 {
		return false
	}
	for _, t := range m.tasks {
		if t.Status == taskPending || t.Status == taskInProgress {
			return false
		}
	}
	return true
}

func withTaskPrefix(taskID string) string {
	if strings.TrimSpace(taskID) == "" {
		return ""
	}
	return taskID + " •"
}

func stripOuterMarkdownFence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if !strings.HasPrefix(s, "```") {
		return s
	}

	// Accept ```\n...\n``` or ```markdown\n...\n```
	firstNL := strings.Index(s, "\n")
	if firstNL == -1 {
		return s
	}
	firstLine := strings.TrimSpace(s[:firstNL])
	if firstLine != "```" && firstLine != "```markdown" && firstLine != "```md" {
		return s
	}
	if !strings.HasSuffix(s, "```") {
		return s
	}

	body := strings.TrimSpace(s[firstNL+1 : len(s)-3])
	if body == "" {
		return ""
	}
	return body
}

func sanitizeMarkdownOutput(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}

	// Exact outer fence.
	if out := stripOuterMarkdownFence(s); out != s {
		return out
	}

	// Common model behavior: preamble + a single fenced markdown block.
	if out, ok := extractSingleFencedMarkdownBlock(s); ok {
		return out
	}

	return s
}

func extractSingleFencedMarkdownBlock(s string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")

	type fence struct {
		line int
		raw  string
	}

	var fences []fence
	for i, line := range lines {
		if isFenceMarker(line) {
			fences = append(fences, fence{line: i, raw: line})
		}
	}

	// Only handle the simple case: one opening + one closing.
	if len(fences) != 2 {
		return "", false
	}

	open := strings.TrimSpace(lines[fences[0].line])
	lang := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(open, "```")))
	if open == "```" || open == "```md" || open == "```markdown" || lang == "md" || lang == "markdown" {
		// ok
	} else {
		// Unknown fence language; don't assume it's markdown.
		return "", false
	}

	start := fences[0].line + 1
	end := fences[1].line
	if start >= end {
		return "", false
	}

	outside := strings.TrimSpace(strings.Join(append(lines[:fences[0].line], lines[fences[1].line+1:]...), "\n"))
	// If there's too much text outside the fence, don't strip it.
	if len(outside) > 200 {
		return "", false
	}

	body := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
	if body == "" {
		return "", false
	}
	return body, true
}

func isFenceMarker(line string) bool {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "```") {
		return true
	}
	// Handle botched closing fences like "------```".
	if strings.HasSuffix(t, "```") {
		before := strings.TrimSpace(strings.TrimSuffix(t, "```"))
		if before != "" && strings.Trim(before, "-") == "" {
			return true
		}
	}
	return false
}

func trimMiddle(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	keep := max - 3
	if keep <= 0 {
		return "..."
	}
	head := keep / 2
	tail := keep - head
	return s[:head] + "..." + s[len(s)-tail:]
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func formatToolCall(st styles, toolName string, rawArgs string, taskID string) string {
	prefix := withTaskPrefix(taskID)
	switch toolName {
	case "web_search":
		var args struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err == nil && strings.TrimSpace(args.Query) != "" {
			return st.logInfo.Render(strings.TrimSpace(prefix + " searching: " + strings.TrimSpace(args.Query)))
		}
		return st.logInfo.Render(strings.TrimSpace(prefix + " searching: " + trimMiddle(rawArgs, 200)))
	case "web_scrape":
		var args struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err == nil && strings.TrimSpace(args.URL) != "" {
			return st.logInfo.Render(strings.TrimSpace(prefix + " scraping: " + strings.TrimSpace(args.URL)))
		}
		return st.logInfo.Render(strings.TrimSpace(prefix + " scraping: " + trimMiddle(rawArgs, 200)))
	default:
		args := strings.TrimSpace(rawArgs)
		if args == "" {
			return st.logInfo.Render(strings.TrimSpace(prefix + " tool: " + toolName))
		}
		return st.logInfo.Render(strings.TrimSpace(prefix + " " + fmt.Sprintf("tool: %s %s", toolName, trimMiddle(args, 200))))
	}
}

func formatToolResult(st styles, toolName string, nbytes int, errText string, taskID string) string {
	prefix := withTaskPrefix(taskID)
	if strings.TrimSpace(errText) != "" {
		switch toolName {
		case "web_search":
			return st.logBad.Render(strings.TrimSpace(prefix + " search error: " + strings.TrimSpace(errText)))
		case "web_scrape":
			return st.logBad.Render(strings.TrimSpace(prefix + " scrape error: " + strings.TrimSpace(errText)))
		default:
			return st.logBad.Render(strings.TrimSpace(prefix + " tool error: " + strings.TrimSpace(errText)))
		}
	}

	switch toolName {
	case "web_search":
		return st.logGood.Render(strings.TrimSpace(prefix + " " + fmt.Sprintf("search done (%d bytes)", nbytes)))
	case "web_scrape":
		return st.logGood.Render(strings.TrimSpace(prefix + " " + fmt.Sprintf("scrape done (%d bytes)", nbytes)))
	default:
		return st.logGood.Render(strings.TrimSpace(prefix + " " + fmt.Sprintf("%s done (%d bytes)", toolName, nbytes)))
	}
}
