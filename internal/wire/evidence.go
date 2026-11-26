package wire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
)

// MetaSchemaVersion 是 meta 文件的结构版本。
const MetaSchemaVersion = 1

// Meta 是 raw/NNNN.meta.json 的内容，键集与键序即字段顺序。
type Meta struct {
	SchemaVersion int `json:"schema_version"`
	// Sequence 是文件序号，等于尝试序号，从 1 起。
	Sequence int `json:"sequence"`
	// Page 是页序号；重试同一页时相同。
	Page int `json:"page"`
	// Attempt 是该页的尝试序号，从 1 起。
	Attempt int    `json:"attempt"`
	Method  string `json:"method"`
	URL     string `json:"url"`
	// SentAt 是请求发出的时刻，ReceivedAt 是这次尝试结束的时刻；都是注入时钟的读数。
	SentAt     string `json:"sent_at"`
	ReceivedAt string `json:"received_at"`
	// Proto 是协议版本，如 HTTP/2.0；没有拿到响应头时为空串。
	Proto string `json:"proto"`
	// Status 是 HTTP 状态码；没有拿到响应头时为 0。
	Status int `json:"status"`
	// Headers 是整理过的响应头，每项是「键、值」。
	Headers          [][2]string `json:"headers"`
	HeadersTruncated bool        `json:"headers_truncated"`
	// BodyBytes 是读到并保存的正文字节数；BodySHA256 是这些字节的 SHA-256。
	BodyBytes  int64  `json:"body_bytes"`
	BodySHA256 string `json:"body_sha256"`
	// BodyComplete 为真表示读到 EOF 且没有被上限截断；没有读到任何字节时也为真。
	BodyComplete bool `json:"body_complete"`
	// Error 是这次尝试的传输错误或读正文错误的说明（净化后），没有错误时为空串。
	Error string `json:"error"`
}

// BodyName 与 MetaName 是第 seq 次尝试的两个证据文件名。文件名只由序号决定，不含上游的任何内容。
func BodyName(seq int) string { return fmt.Sprintf("%04d.body", seq) }
func MetaName(seq int) string { return fmt.Sprintf("%04d.meta.json", seq) }

// Stamp 把时刻写成证据里的样子：UTC、到毫秒。
func Stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// Recorder 把每次尝试的证据写到输出目录的 raw/ 下。它不做别的文件操作，也不知道 raw/ 是谁建的。
type Recorder struct {
	fs    outdir.FS
	dir   string
	clock clock.Clock
	next  int
}

// NewRecorder 建一个证据记录器：证据写到 dir 下的 raw/，时刻取自 c。
func NewRecorder(fs outdir.FS, dir string, c clock.Clock) *Recorder {
	return &Recorder{fs: fs, dir: dir, clock: c, next: 1}
}

// Next 是下一次尝试将使用的序号。
func (r *Recorder) Next() int { return r.next }

// Save 落盘一次尝试的证据：先写正文（读到了字节才写），再写 meta（它是这次记录的收尾标记）。
// meta 的 Sequence 与 BodyBytes 等由调用方填好；seq 必须等于下一个序号（从 1 起，连续）。
// 任何一步写失败都返回本地读写错误（退出 4、out_write），位置是相对输出目录的路径，之后不再往下写。
func (r *Recorder) Save(meta Meta, body []byte) error {
	seq := meta.Sequence
	if seq != r.next {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"证据序号不连续：应为 %d，得到 %d", r.next, seq)
	}
	if len(body) > 0 {
		if err := r.write(BodyName(seq), body); err != nil {
			return err
		}
	}
	raw, err := encodeMeta(meta)
	if err != nil {
		return domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"序列化证据的 meta 失败: %v", err)
	}
	if err := r.write(MetaName(seq), raw); err != nil {
		return err
	}
	r.next = seq + 1
	return nil
}

// encodeMeta 把 meta 写成两空格缩进、LF、末尾换行的 JSON，不做 HTML 转义：
// 证据是给人看的，地址里的 & 不该写成 \u0026。
func encodeMeta(meta Meta) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(meta); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// write 原子写出一个证据文件；失败时消息带上系统错误，位置是相对输出目录的路径。
func (r *Recorder) write(name string, data []byte) error {
	rel := filepath.Join("raw", name)
	if err := r.fs.WriteFile(filepath.Join(r.dir, rel), data); err != nil {
		return domain.NewFault(domain.FaultIO, domain.ReasonOutWrite, rel,
			"保存原始证据 %s 失败: %s", filepath.Join(r.dir, rel), domain.CleanText(ErrText(err), domain.MaxFragmentBytes))
	}
	return nil
}

// ErrText 取系统错误里最里层的说明，去掉 url.Error 那层带 URL 的前缀。
func ErrText(err error) string {
	var ue interface{ Unwrap() error }
	for err != nil && errors.As(err, &ue) {
		next := ue.Unwrap()
		if next == nil {
			break
		}
		err = next
	}
	return err.Error()
}

// BodySHA 返回正文字节的 SHA-256，写成 64 位小写十六进制。
func BodySHA(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
