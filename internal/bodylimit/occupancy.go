package bodylimit

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

// OccScenario 是一个慢请求占用连接的真实套接字场景。
type OccScenario struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	MsgKiB      int     `json:"msg_kib"`
	LimitKiB    int     `json:"limit_kib"`
	BPSKiB      int     `json:"send_rate_kib_per_s"`
	MsgBytes    int64   `json:"msg_bytes"`
	LimitBytes  int64   `json:"limit_bytes"`
	ServedBytes int64   `json:"served_bytes"` // 网关在切点前实际读取的字节 min(M,L)
	PredHoldMS  float64 `json:"pred_hold_ms"` // 模型预测占用 = served/bps
	MeasuredMS  float64 `json:"measured_hold_ms"`
	Ratio       float64 `json:"ratio"` // measured / predicted
	Cut         bool    `json:"cut"`
	ClientErr   string  `json:"client_err,omitempty"`
	Pass        bool    `json:"pass"`
	Detail      string  `json:"detail"`
}

// OccupancyReport 是占用实测的完整结果。
type OccupancyReport struct {
	GeneratedUTC string        `json:"generated_utc"`
	Transport    string        `json:"transport"`
	Note         string        `json:"note"`
	Scenarios    []OccScenario `json:"scenarios"`
	AllPass      bool          `json:"all_pass"`
}

// occupancySpec 定义八个场景：前四个对应四组网格在定速慢发送下的占用，
// O5/O6 证明 L≥M_max 后再加大上限不改变合法报文占用与成功率，
// O7/O8 证明对同一慢速超限报文，上限从 256KiB 提到 1MiB 会让连接占用线性变长 4 倍。
func occupancySpecs() []struct {
	id, name                 string
	msgKiB, limitKiB, bpsKiB int
} {
	const b = 256 // 256 KiB/s 的定速发送（回环上用分块+ deficit 校正模拟慢客户端）
	return []struct {
		id, name                 string
		msgKiB, limitKiB, bpsKiB int
	}{
		{"O1", "G1 慢发 64KiB 报文 / L=32KiB，切点 32KiB", 64, 32, b},
		{"O2", "G2 慢发 64KiB 报文 / L=128KiB，整包 64KiB 读完", 64, 128, b},
		{"O3", "G3 慢发 256KiB 报文 / L=32KiB，切点 32KiB", 256, 32, b},
		{"O4", "G4 慢发 256KiB 报文 / L=128KiB，切点 128KiB", 256, 128, b},
		{"O5", "推荐档 L=256KiB：256KiB 合法最大报文整包读完", 256, 256, b},
		{"O6", "过大上限 L=512KiB：同一 256KiB 报文，占用与 O5 相同", 256, 512, b},
		{"O7", "慢速超限 2MiB 报文 / L=256KiB：切点 256KiB，约 1s", 2048, 256, b},
		{"O8", "慢速超限 2MiB 报文 / L=1MiB：切点 1MiB，约 4s（上限 ×4，占用 ×4）", 2048, 1024, b},
	}
}

// RunOccupancyProof 对每个场景起一个真实 TCP 回环服务端：
// 服务端模拟网关的切片读取——M>L 时精确读 L 字节即到达切点并计时；
// M≤L 时读到客户端半关闭（EOF）为止。客户端用 deficit 校正的定速写发送全部字节。
// 计时是服务端视角的「连接被请求体占用直到切点/读完」时长，不是虚拟时钟。
func RunOccupancyProof(dir string) (*OccupancyReport, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	rep := &OccupancyReport{
		GeneratedUTC: nowUTC(),
		Transport:    "real-tcp-loopback-paced-writes",
		Note:         "服务端计时=网关读到切点(L<M)或读完(M<=L)的连接占用；发送速率 256KiB/s，16KiB 分块、按块定时先睡后写",
	}
	allPass := true
	for _, spec := range occupancySpecs() {
		m := int64(spec.msgKiB) * KiB
		l := int64(spec.limitKiB) * KiB
		bps := int64(spec.bpsKiB) * KiB
		predServed, predMS := OccupancyPrediction(m, l, bps)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		type srvResult struct {
			ms  float64
			err error
		}
		srvCh := make(chan srvResult, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				srvCh <- srvResult{err: err}
				return
			}
			defer conn.Close()
			t0 := time.Now()
			if m > l {
				buf := make([]byte, l)
				_, err := readFull(conn, buf) // 精确读到上限字节 = 切片切点
				if err != nil {
					srvCh <- srvResult{ms: float64(time.Since(t0).Microseconds()) / 1000, err: err}
					return
				}
			} else {
				_, err := io.Copy(io.Discard, conn) // 读到客户端 CloseWrite 的 EOF
				if err != nil {
					srvCh <- srvResult{ms: float64(time.Since(t0).Microseconds()) / 1000, err: err}
					return
				}
			}
			srvCh <- srvResult{ms: float64(time.Since(t0).Microseconds()) / 1000.0}
		}()

		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			ln.Close()
			return nil, err
		}
		body := SampleBody(1000+int(spec.id[1]-'0'), m) // 仅用于产生恰好 m 字节的可发送内容
		clientErr := pacedWrite(conn, body, bps)
		// 整包读完场景需要半关闭写端，服务端才能收到 EOF。
		if m <= l {
			_ = conn.(*net.TCPConn).CloseWrite()
		}
		_ = conn.Close()
		_ = ln.Close()

		sr := <-srvCh
		sc := OccScenario{
			ID: spec.id, Name: spec.name,
			MsgKiB: spec.msgKiB, LimitKiB: spec.limitKiB, BPSKiB: spec.bpsKiB,
			MsgBytes: m, LimitBytes: l, ServedBytes: predServed,
			PredHoldMS: predMS, MeasuredMS: sr.ms,
			Cut: m > l, ClientErr: errString(clientErr),
		}
		if predMS > 0 {
			sc.Ratio = sr.ms / predMS
		}
		// 判据：实测/预测落在 [0.7, 1.8]（WSL2 调度余量）；切点场景服务端读满即计时，
		// 定速 deficit 校正使累计漂移很小。
		sc.Pass = sr.err == nil && sc.Ratio >= 0.7 && sc.Ratio <= 1.8 && sr.ms > 0
		if !sc.Pass {
			allPass = false
			sc.Detail = "计时偏离预测区间或服务端读失败"
		} else {
			sc.Detail = "占用时长与 min(M,L)/b 线性模型一致"
		}
		rep.Scenarios = append(rep.Scenarios, sc)
	}

	// 结构性断言（不依赖精确计时）：O6 与 O5 都是读完同一 256KiB 报文，
	// 占用应同阶；O8 切点字节是 O7 的 4 倍，占用应约 4 倍。
	idx := map[string]int{}
	for i, s := range rep.Scenarios {
		idx[s.ID] = i
	}
	markFail := func(id, detail string) {
		i := idx[id]
		rep.Scenarios[i].Pass = false
		rep.Scenarios[i].Detail = detail
		allPass = false
	}
	if o5, o6 := rep.Scenarios[idx["O5"]], rep.Scenarios[idx["O6"]]; o5.MeasuredMS > 0 && o6.MeasuredMS > 0 {
		r := o6.MeasuredMS / o5.MeasuredMS
		if r < 0.6 || r > 1.6 {
			markFail("O6", fmtRatio(r)+"：O6/O5 占用比超出同阶区间（L 加大但报文相同，占用不应变长）")
		}
	}
	if o7, o8 := rep.Scenarios[idx["O7"]], rep.Scenarios[idx["O8"]]; o7.MeasuredMS > 0 && o8.MeasuredMS > 0 {
		r := o8.MeasuredMS / o7.MeasuredMS
		if r < 3.0 || r > 5.0 {
			markFail("O8", fmtRatio(r)+"：O8/O7 占用比不在 4× 附近（切点上限 256KiB→1MiB）")
		}
	}
	rep.AllPass = allPass

	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "occupancy.json"), b, 0o644); err != nil {
		return nil, err
	}
	return rep, nil
}

func fmtRatio(r float64) string {
	return fmt.Sprintf("%.2f", r)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// pacedWrite 以约 bps 字节/秒的速率把 data 写入 conn：16KiB 一块，
// 第 k 块在 (k+1)*chunk/bps 时刻才发出（先定时后写），因此块对齐的切点 L
// 的到达时刻恰好≈ L/bps，不受首块突发与 sleep 过冲累计影响。
// 切点场景下服务端读满 L 即关闭，客户端后续写可能收到 broken pipe，
// 该错误由调用方记录，不影响服务端计时证据。
func pacedWrite(conn net.Conn, data []byte, bps int64) error {
	const chunk = 16 * KiB
	interval := time.Duration(float64(chunk) / float64(bps) * float64(time.Second))
	start := time.Now()
	sent := 0
	chunkIdx := 0
	for sent < len(data) {
		target := time.Duration(chunkIdx+1) * interval
		if d := target - time.Since(start); d > 0 {
			time.Sleep(d)
		}
		end := sent + int(chunk)
		if end > len(data) {
			end = len(data)
		}
		if _, err := conn.Write(data[sent:end]); err != nil {
			return err
		}
		sent = end
		chunkIdx++
	}
	return nil
}

// readFull 精确读满 buf（用于切点场景：读到 L 字节即到达上限切片点）。
func readFull(c net.Conn, buf []byte) (int, error) {
	got := 0
	for got < len(buf) {
		n, err := c.Read(buf[got:])
		got += n
		if err != nil {
			return got, err
		}
	}
	return got, nil
}
