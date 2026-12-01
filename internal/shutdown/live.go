package shutdown

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"sync/atomic"
	"time"

	"gosvc/internal/health"
)

// LiveCheck 是真实套接字证据里的一条断言。
type LiveCheck struct {
	ID     string `json:"id"`
	Desc   string `json:"desc"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

// LiveScenario 是一次真实回环 HTTP 停机演练的观测记录。
type LiveScenario struct {
	ID string `json:"id"`
	// Name 人类可读名称。
	Name string `json:"name"`
	// Order 演练的停机顺序。
	Order Order `json:"order"`
	// PollHoldMS 长轮询处理器实际挂起时长（按题面 30/600s 等比缩小的毫秒档）。
	PollHoldMS int64 `json:"poll_hold_ms"`
	// CapMS 排空上限（缩小档）。
	CapMS int64 `json:"cap_ms"`

	AdmittedAfterAnnounce      bool   `json:"admitted_after_announce"`
	AcceptedBeforeTeardown     bool   `json:"accepted_before_teardown"`
	ClientGotResponse          bool   `json:"client_got_response"`
	ClientStatusCode           int    `json:"client_status_code,omitempty"`
	ClientError                string `json:"client_error,omitempty"`
	ElapsedMS                  int64  `json:"elapsed_ms"`
	ListenerRefusedAfterClose  bool   `json:"listener_refused_after_close"`
	Drained                    bool   `json:"drained,omitempty"`
	TrackedRemainingAtDeadline int    `json:"tracked_remaining_at_deadline,omitempty"`

	Checks []LiveCheck `json:"checks"`
	// Pass 表示「观测到的结果与该顺序的定理预测一致」。
	Pass bool `json:"pass"`
}

// LiveProof 是 RunLiveProof 的完整证据。
type LiveProof struct {
	GeneratedAt time.Time       `json:"generated_at"`
	GoVersion   string          `json:"go_version"`
	Scenarios   []*LiveScenario `json:"scenarios"`
	AllPassed   bool            `json:"all_passed"`
}

type clientOutcome struct {
	gotResp bool
	status  int
	err     string
	elapsed time.Duration
}

// newLoopbackServer 起一个随机端口的回环 HTTP 服务，返回 base URL、listener 与 server。
func newLoopbackServer(handler http.Handler) (string, net.Listener, *http.Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, nil, err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), ln, srv, nil
}

// longPollHandler 构造一个长轮询处理器：进入时发 accepted 信号，挂起 hold 后回 200。
// 若 tr 非 nil，每条连接都在 Tracker 登记（修复后的做法）；为 nil 时模拟事故里
// 「长轮询不进在途计数」的旧路径。
func longPollHandler(hold time.Duration, tr *health.Tracker, accepted chan<- struct{}, acceptedAt *atomic.Int64) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/longpoll", func(w http.ResponseWriter, r *http.Request) {
		if tr != nil {
			release := tr.Acquire("longpoll-" + r.URL.Query().Get("tag"))
			defer release()
		}
		acceptedAt.Store(time.Now().UnixNano())
		select {
		case accepted <- struct{}{}:
		default:
		}
		// 长轮询：挂起到 hold 结束（或连接被强拆，此时本 goroutine 随进程外的
		// 连接关闭而写失败；演练进程不退出，sleep 仍会结束，仅用于计时）。
		timer := time.NewTimer(hold)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "longpoll-ok-after-"+hold.String())
	})
	return mux
}

func doLongPoll(base string, tag string, timeout time.Duration) clientOutcome {
	client := &http.Client{Timeout: timeout}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/longpoll?tag="+tag, nil)
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		return clientOutcome{gotResp: false, err: err.Error(), elapsed: elapsed}
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	return clientOutcome{gotResp: true, status: resp.StatusCode, elapsed: elapsed}
}

// probeRefused 在监听关闭后发一个【全新连接】的短请求，期望拨号被拒。
// 必须用独立 Transport 并禁用 keep-alive：否则会复用长轮询客户端留在
// DefaultTransport 空闲池里的既有连接，把「旧连接仍活着」误判成「监听仍接受」。
func probeRefused(base string) (bool, string) {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext,
		DisableKeepAlives:     true,
		MaxIdleConns:          1,
		IdleConnTimeout:       100 * time.Millisecond,
		ResponseHeaderTimeout: 1500 * time.Millisecond,
	}
	client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	resp, err := client.Do(req)
	if resp != nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		resp.Body.Close()
		tr.CloseIdleConnections()
		return false, fmt.Sprintf("probe got HTTP %d body=%q（说明新连接被接受）", resp.StatusCode, string(body))
	}
	tr.CloseIdleConnections()
	return err != nil, "probe error: " + err.Error()
}

func check(sc *LiveScenario, id, desc string, pass bool, detail string) {
	sc.Checks = append(sc.Checks, LiveCheck{ID: id, Desc: desc, Pass: pass, Detail: detail})
}

// RunLiveProof 在真实回环套接字上跑三组缩小时长的停机演练。
// 任何一组的观测与定理预测不符都会反映在 Scenario.Pass / AllPassed 上。
func RunLiveProof() (*LiveProof, error) {
	proof := &LiveProof{GeneratedAt: time.Now().UTC(), GoVersion: runtime.Version()}

	// ---------- L1：反序（先排空计数窗口、监听一直开着，最后强拆）----------
	{
		const hold = 500 * time.Millisecond
		const capW = 180 * time.Millisecond
		sc := &LiveScenario{ID: "L1-buggy-drain-first", Name: "反序：宣布后监听仍开，9.06 式新长连接被强切",
			Order: OrderDrainFirst, PollHoldMS: hold.Milliseconds(), CapMS: capW.Milliseconds()}
		accepted := make(chan struct{}, 1)
		var acceptedNano atomic.Int64
		base, ln, srv, err := newLoopbackServer(longPollHandler(hold, nil, accepted, &acceptedNano))
		if err != nil {
			return nil, fmt.Errorf("L1 listen: %w", err)
		}

		announceAt := time.Now()
		// 宣布停机（等价于 health 转 down + 网关收到停机信号），但不关闭监听。
		// 宣布之后才发起长轮询：复现 9.05 宣布 / 9.06 仍接入。
		outCh := make(chan clientOutcome, 1)
		go func() { outCh <- doLongPoll(base, "L1", 3*time.Second) }()

		select {
		case <-accepted:
		case <-time.After(3 * time.Second):
			check(sc, "L1-accepted", "宣布后的长轮询在拆连前被监听接受", false, "等待 accepted 信号超时")
		}
		acceptedAt := time.Unix(0, acceptedNano.Load())
		sc.AdmittedAfterAnnounce = !acceptedAt.IsZero() && !acceptedAt.Before(announceAt)
		teardownAt := announceAt.Add(capW)
		sc.AcceptedBeforeTeardown = !acceptedAt.IsZero() && acceptedAt.Before(teardownAt)

		// 反序流程的「排空窗口」结束：此时才关监听并强拆所有连接。
		timer := time.NewTimer(time.Until(teardownAt))
		<-timer.C
		_ = ln.Close()
		_ = srv.Close() // 强拆在途连接（事故里进程退出/连接被 reset 的等价动作）
		teardownDone := time.Now()

		var out clientOutcome
		select {
		case out = <-outCh:
		case <-time.After(5 * time.Second):
			out = clientOutcome{err: "client outcome timeout"}
		}
		sc.ClientGotResponse = out.gotResp
		sc.ClientStatusCode = out.status
		sc.ClientError = out.err
		sc.ElapsedMS = out.elapsed.Milliseconds()
		refused, probeDetail := probeRefused(base)
		sc.ListenerRefusedAfterClose = refused

		check(sc, "L1-admit-after-announce", "宣布停机之后仍有新长连接被接入（题面 9.06 现象）",
			sc.AdmittedAfterAnnounce, fmt.Sprintf("announce=%s accepted=%s", announceAt.Format("15:04:05.000"), acceptedAt.Format("15:04:05.000")))
		check(sc, "L1-admit-before-teardown", "该连接在反序排空窗口结束前已建立",
			sc.AcceptedBeforeTeardown, fmt.Sprintf("teardown=%s", teardownDone.Format("15:04:05.000")))
		check(sc, "L1-cut-before-response", "P=500ms > D=180ms：连接在回包前被强切，客户端拿不到 200（漏接）",
			!out.gotResp, "client="+out.err)
		check(sc, "L1-refused-after-close", "监听关闭后的全新连接被快速拒绝",
			sc.ListenerRefusedAfterClose, probeDetail)
		sc.Pass = allChecksPass(sc)
		proof.Scenarios = append(proof.Scenarios, sc)
	}

	// ---------- L2：正确顺序（先关监听，再排空全部在册长轮询，上限足够）----------
	{
		const hold = 250 * time.Millisecond
		const drainTimeout = 2 * time.Second
		sc := &LiveScenario{ID: "L2-correct-close-first", Name: "正序：先关监听，在册长轮询在 P 内自然回包",
			Order: OrderCloseFirst, PollHoldMS: hold.Milliseconds(), CapMS: drainTimeout.Milliseconds()}
		tr := health.NewTracker()
		accepted := make(chan struct{}, 1)
		var acceptedNano atomic.Int64
		base, ln, srv, err := newLoopbackServer(longPollHandler(hold, tr, accepted, &acceptedNano))
		if err != nil {
			return nil, fmt.Errorf("L2 listen: %w", err)
		}

		// 停机前先有一条长轮询已建立（T0 之前就在册）。
		outCh := make(chan clientOutcome, 1)
		go func() { outCh <- doLongPoll(base, "L2", 3*time.Second) }()
		select {
		case <-accepted:
		case <-time.After(3 * time.Second):
			check(sc, "L2-accepted", "停机前长轮询已建立", false, "accepted 超时")
		}

		announceAt := time.Now()
		// 正确顺序第 1+2 步：宣布 + 立即关监听（新连接从此无法建立）。
		_ = ln.Close()
		listenerClosedAt := time.Now()
		// 第 3 步：排空连接台账；D=2s > P=250ms，长轮询应自然完成。
		drained := tr.Wait(drainTimeout)
		drainEndedAt := time.Now()
		sc.Drained = drained
		sc.TrackedRemainingAtDeadline = tr.Active()

		var out clientOutcome
		select {
		case out = <-outCh:
		case <-time.After(5 * time.Second):
			out = clientOutcome{err: "client outcome timeout"}
		}
		sc.ClientGotResponse = out.gotResp
		sc.ClientStatusCode = out.status
		sc.ClientError = out.err
		sc.ElapsedMS = out.elapsed.Milliseconds()
		refused, probeDetail := probeRefused(base)
		sc.ListenerRefusedAfterClose = refused
		_ = srv.Close()

		orderOK := !announceAt.After(listenerClosedAt) && listenerClosedAt.Before(drainEndedAt)
		check(sc, "L2-listener-before-drain", "宣布 → 关监听 → 排空结束 的时序成立（先关监听再排空）",
			orderOK, fmt.Sprintf("announce=%s closed=%s drainEnd=%s",
				announceAt.Format("15:04:05.000"), listenerClosedAt.Format("15:04:05.000"), drainEndedAt.Format("15:04:05.000")))
		check(sc, "L2-tracker-drained", "连接台账在沿用上限内清零", drained && sc.TrackedRemainingAtDeadline == 0,
			fmt.Sprintf("drained=%v remaining=%d", drained, sc.TrackedRemainingAtDeadline))
		check(sc, "L2-longpoll-served", "在册长轮询拿到 200（D≥P，无漏接）",
			out.gotResp && out.status == http.StatusOK, fmt.Sprintf("status=%d err=%s elapsed=%dms", out.status, out.err, out.elapsed.Milliseconds()))
		check(sc, "L2-new-conn-refused", "关监听后的【全新连接】被拒绝，不会混入排空窗口",
			sc.ListenerRefusedAfterClose, probeDetail)
		sc.Pass = allChecksPass(sc)
		proof.Scenarios = append(proof.Scenarios, sc)
	}

	// ---------- L3：顺序正确但排空上限 < 最长轮询（证明上限由 P_max 反解）----------
	{
		const hold = 500 * time.Millisecond
		const capW = 120 * time.Millisecond
		sc := &LiveScenario{ID: "L3-correct-underbound", Name: "正序但 D<P：先关监听仍救不回超长轮询",
			Order: OrderCloseFirst, PollHoldMS: hold.Milliseconds(), CapMS: capW.Milliseconds()}
		tr := health.NewTracker()
		accepted := make(chan struct{}, 1)
		var acceptedNano atomic.Int64
		base, ln, srv, err := newLoopbackServer(longPollHandler(hold, tr, accepted, &acceptedNano))
		if err != nil {
			return nil, fmt.Errorf("L3 listen: %w", err)
		}

		outCh := make(chan clientOutcome, 1)
		go func() { outCh <- doLongPoll(base, "L3", 3*time.Second) }()
		select {
		case <-accepted:
		case <-time.After(3 * time.Second):
			check(sc, "L3-accepted", "长轮询已建立", false, "accepted 超时")
		}

		_ = ln.Close() // 顺序正确：先关监听
		drained := tr.Wait(capW)
		sc.Drained = drained
		sc.TrackedRemainingAtDeadline = tr.Active()
		// 上限到点仍有在册长连接 → 强制拆连。
		_ = srv.Close()

		var out clientOutcome
		select {
		case out = <-outCh:
		case <-time.After(5 * time.Second):
			out = clientOutcome{err: "client outcome timeout"}
		}
		sc.ClientGotResponse = out.gotResp
		sc.ClientStatusCode = out.status
		sc.ClientError = out.err
		sc.ElapsedMS = out.elapsed.Milliseconds()
		refused, probeDetail := probeRefused(base)
		sc.ListenerRefusedAfterClose = refused

		check(sc, "L3-deadline-not-drained", "D=120ms < P=500ms：排空上限到点台账非空",
			!drained && sc.TrackedRemainingAtDeadline == 1,
			fmt.Sprintf("drained=%v remaining=%d", drained, sc.TrackedRemainingAtDeadline))
		check(sc, "L3-cut-despite-correct-order", "顺序正确但上限不足，长轮询仍被强切（漏接）",
			!out.gotResp, "client="+out.err)
		check(sc, "L3-refused-after-close", "关监听后的全新连接被拒绝",
			sc.ListenerRefusedAfterClose, probeDetail)
		sc.Pass = allChecksPass(sc)
		proof.Scenarios = append(proof.Scenarios, sc)
	}

	proof.AllPassed = true
	for _, sc := range proof.Scenarios {
		if !sc.Pass {
			proof.AllPassed = false
		}
	}
	return proof, nil
}

func allChecksPass(sc *LiveScenario) bool {
	if len(sc.Checks) == 0 {
		return false
	}
	for _, c := range sc.Checks {
		if !c.Pass {
			return false
		}
	}
	return true
}

// ErrLiveProofFailed 表示真实套接字证据中有断言未过。
var ErrLiveProofFailed = errors.New("live ordering proof checks failed")
