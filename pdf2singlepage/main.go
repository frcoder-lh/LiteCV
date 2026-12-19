// pdf2singlepage —— 把多页 PDF 纵向拼接成一页（页高自适应，不分页）
//
// 原理：读取 PDF 各页的页面内容与资源，把每页封装成 Form XObject，
// 新建一个「页宽 × 各页高度之和」的单页，按顺序把各页绘制到对应位置。
// 默认先用 PDFium(WASM) 渲染每页，测量并裁去上下空白，使相邻两页内容紧贴、
// 无空白间距，最终页上下留白一致。输出为矢量 PDF，文字可选中、可搜索。
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

const version = "1.2.0"

const usageText = `pdf2singlepage —— 将多页 PDF 纵向拼接为一页（高度自适应，不分页）

用法：
  pdf2singlepage.exe [选项] <输入.pdf> [更多输入.pdf...]

选项：
  -o, --out <文件>        输出 PDF 路径（默认：第一个输入文件同目录的「文件名_single.pdf」）
  -w, --width <pt>        输出页宽，单位 pt（1pt = 1/72 英寸，A4 宽约 595pt）；默认自动 = 最宽页面
  --scale <倍率>          页面缩放倍率，默认 1（范围 0.05 ~ 10）
  --gap <pt>              相邻两页之间的垂直间距，默认 0（默认已裁去页间空白，无需再设）
  --margin <pt>           整页四周留白；默认自动 = 原文档第一页的上边距（上下留白始终一致；
                          设为 0 则完全贴边）
  --no-trim               关闭自动裁白边：保留每页原始尺寸直接拼接（默认会自动裁去每页上下空白，
                          让相邻两页内容紧贴、没有空白间距）
  --align <center|left|right>
                          各页宽度不一致时的水平对齐方式，默认 center
  --password <密码>       加密 PDF 的打开密码（输出为不加密的 PDF）
  -v, --version           显示版本
  -h, --help              显示帮助

示例：
  pdf2singlepage.exe 文档.pdf
  pdf2singlepage.exe -o D:\out\all.pdf -w 595 -scale 0.8 -gap 10 文档.pdf
  pdf2singlepage.exe a.pdf b.pdf c.pdf
  把一个或多个 PDF 文件直接拖到 pdf2singlepage.exe 图标上，结果保存在 PDF 同目录。

说明：
  - 默认自动裁去每页上下的空白边，使相邻两页之间没有空白间距；最终页上方、下方留白
    默认取原文档第一页的上边距并保持一致（也可用 --margin 指定，设为 0 则完全贴边）。
    加 --no-trim 可保留每页原始尺寸（此时 --margin 默认 0）。
  - 带有整页背景色/边框的页面不会被误裁；完全空白的页面会被跳过。
  - 多个输入文件会按参数顺序首尾相接，合并拼成一页。
  - 只指定 -w 时，比页宽更宽的页面会等比缩小到页宽以内；较窄的页面保持比例并水平居中。
  - 输出页高 = 各页（裁切后）缩放高度之和 + 页间距 + 上下留白，自动计算。
`

// ---------------------------------------------------------------------------
// Windows 控制台辅助
// ---------------------------------------------------------------------------

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleCP    = kernel32.NewProc("SetConsoleCP")
	procSetConsoleOutCP = kernel32.NewProc("SetConsoleOutputCP")
	procGetConsoleProcs = kernel32.NewProc("GetConsoleProcessList")
)

func setConsoleUTF8() {
	procSetConsoleCP.Call(65001)
	procSetConsoleOutCP.Call(65001)
}

// consoleProcessCount 返回附着在当前控制台上的进程数。
// 双击或拖拽到 exe 启动时，控制台只属于自己（返回 1）；从终端启动时会包含 shell（>=2）。
func consoleProcessCount() int {
	var pids [8]uint32
	n, _, _ := procGetConsoleProcs.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	runtime.KeepAlive(pids)
	return int(n)
}

// ---------------------------------------------------------------------------
// 参数解析
// ---------------------------------------------------------------------------

type options struct {
	outPath   string
	widthPt   float64 // 0 表示自动
	scale     float64
	gapPt     float64
	marginPt  float64
	marginSet bool // 是否显式指定了 --margin；未指定时默认取原文档第一页上边距
	trim      bool // 是否自动裁去每页上下空白（默认开启）
	align     string
	password  string
}

func defaultOptions() options {
	return options{scale: 1.0, trim: true, align: "center"}
}

func parseArgs(args []string) (opt options, inputs []string, help bool, ver bool, err error) {
	opt = defaultOptions()
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if endFlags || a == "-" || !strings.HasPrefix(a, "-") {
			inputs = append(inputs, a)
			continue
		}
		if a == "--" {
			endFlags = true
			continue
		}
		name := a
		inline := ""
		hasInline := false
		if idx := strings.Index(a, "="); idx > 0 {
			name = a[:idx]
			inline = a[idx+1:]
			hasInline = true
		}
		val := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("选项 %s 缺少参数值", name)
			}
			i++
			return args[i], nil
		}
		parseFloat := func(purpose string) (float64, error) {
			v, e := val()
			if e != nil {
				return 0, e
			}
			f, e := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if e != nil {
				return 0, fmt.Errorf("%s 必须是数字: %q", purpose, v)
			}
			return f, nil
		}
		switch name {
		case "-h", "--help", "/?":
			help = true
		case "-v", "--version", "-V":
			ver = true
		case "-o", "--out", "--output", "-out":
			v, e := val()
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.outPath = v
		case "-w", "--width", "-width":
			f, e := parseFloat("--width")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.widthPt = f
		case "--scale", "-scale":
			f, e := parseFloat("--scale")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.scale = f
		case "--gap", "-gap":
			f, e := parseFloat("--gap")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.gapPt = f
		case "--margin", "-margin":
			f, e := parseFloat("--margin")
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.marginPt = f
			opt.marginSet = true
		case "--align", "-align":
			v, e := val()
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.align = strings.ToLower(v)
		case "--trim", "-trim":
			if hasInline {
				opt.trim = inline != "false" && inline != "0"
			} else {
				opt.trim = true
			}
		case "--no-trim", "-no-trim":
			opt.trim = false
		case "--password", "-password":
			v, e := val()
			if e != nil {
				return opt, nil, false, false, e
			}
			opt.password = v
		default:
			return opt, nil, false, false, fmt.Errorf("未知选项: %s", name)
		}
	}
	return opt, inputs, help, ver, nil
}

func validateOptions(opt options) error {
	if opt.widthPt != 0 && (opt.widthPt < 50 || opt.widthPt > 20000) {
		return fmt.Errorf("--width %.1f 超出范围（50 ~ 20000 pt，0 表示自动）", opt.widthPt)
	}
	if opt.scale < 0.05 || opt.scale > 10 {
		return fmt.Errorf("--scale %.2f 超出范围（0.05 ~ 10）", opt.scale)
	}
	if opt.gapPt < 0 || opt.gapPt > 2000 {
		return fmt.Errorf("--gap %.1f 超出范围（0 ~ 2000 pt）", opt.gapPt)
	}
	if opt.marginPt < 0 || opt.marginPt > 2000 {
		return fmt.Errorf("--margin %.1f 超出范围（0 ~ 2000 pt）", opt.marginPt)
	}
	if opt.align != "center" && opt.align != "left" && opt.align != "right" {
		return fmt.Errorf("--align 只能是 center、left 或 right，收到 %q", opt.align)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 页面几何信息
// ---------------------------------------------------------------------------

// pageBox 返回页面用于显示的区域（优先 CropBox，其次 MediaBox），并修正反向坐标。
func pageBox(inh *model.InheritedPageAttrs) (types.Rectangle, error) {
	var box *types.Rectangle
	if inh.CropBox != nil {
		box = inh.CropBox
	} else if inh.MediaBox != nil {
		box = inh.MediaBox
	} else {
		return types.Rectangle{}, errors.New("页面缺少 MediaBox")
	}
	r := *box
	if r.UR.X < r.LL.X {
		r.LL.X, r.UR.X = r.UR.X, r.LL.X
	}
	if r.UR.Y < r.LL.Y {
		r.LL.Y, r.UR.Y = r.UR.Y, r.LL.Y
	}
	if r.Width() <= 0 || r.Height() <= 0 {
		return types.Rectangle{}, fmt.Errorf("页面尺寸无效（%.2f × %.2f）", r.Width(), r.Height())
	}
	return r, nil
}

// normalizeRotation 把任意角度折算到 0/90/180/270。
func normalizeRotation(rot int) int {
	r := ((rot % 360) + 360) % 360
	switch r {
	case 90, 180, 270:
		return r
	default:
		return 0
	}
}

// rotatedBox 返回考虑页面旋转后的显示区域（90/270 度时宽高互换）。
func rotatedBox(r types.Rectangle, rotNorm int) types.Rectangle {
	if rotNorm == 90 || rotNorm == 270 {
		w, h := r.Width(), r.Height()
		r.UR.X = r.LL.X + h
		r.UR.Y = r.LL.Y + w
	}
	return r
}

// ---------------------------------------------------------------------------
// 自动裁白边（用 PDFium WASM 渲染每页，找出上下空白区域）
// ---------------------------------------------------------------------------

const (
	// RGB 各通道都 >= 该值视为白色空白（仅裁纯白/近白边，浅色背景、边框都会被当作内容保留）。
	trimWhiteThreshold = 250
	// 裁切时保留的安全余量（pt），避免贴得太紧切到抗锯齿边缘；约 0.09 mm，肉眼不可见。
	trimPadPt = 0.25
	trimDPI   = 72
)

// trimInfo 表示一页上下空白裁切量（显示方向，单位 pt）。
type trimInfo struct {
	top, bottom float64 // 从页面上边 / 下边裁掉的空白高度
	origTop     float64 // 原始上边距（未扣安全余量），用于默认 --margin
	blank       bool    // 整页完全空白
	ok          bool    // 是否成功测量（false 表示不裁切）
}

// measureVerticalTrims 渲染每一页并测量上下纯白空白带。
func measureVerticalTrims(pdfPath string, srcs []srcPage) ([]trimInfo, error) {
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil {
		return nil, err
	}
	pool, err := webassembly.Init(webassembly.Config{MinIdle: 1, MaxIdle: 1, MaxTotal: 1})
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	inst, err := pool.GetInstance(30 * time.Second)
	if err != nil {
		return nil, err
	}
	defer inst.Close()

	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &pdfBytes})
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	}()

	pc, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil {
		return nil, err
	}
	if pc.PageCount != len(srcs) {
		return nil, fmt.Errorf("渲染器页数(%d)与解析页数(%d)不一致", pc.PageCount, len(srcs))
	}

	out := make([]trimInfo, len(srcs))
	for i := range srcs {
		ti, err := measurePageTrim(inst, doc.Document, i, &srcs[i])
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: %v", i+1, err)
		}
		out[i] = ti
	}
	return out, nil
}

// rowHasInk 判断渲染图中的某一行是否存在非白色像素。
func rowHasInk(pix []byte, stride, y, width int) bool {
	row := pix[y*stride : y*stride+width*4]
	for x := 0; x < width; x++ {
		o := x * 4
		if row[o] < trimWhiteThreshold || row[o+1] < trimWhiteThreshold || row[o+2] < trimWhiteThreshold {
			return true
		}
	}
	return false
}

func measurePageTrim(inst pdfium.Pdfium, doc references.FPDF_DOCUMENT, idx int, src *srcPage) (trimInfo, error) {
	page := requests.Page{ByIndex: &requests.PageByIndex{Document: doc, Index: idx}}
	resp, err := inst.RenderPageInDPI(&requests.RenderPageInDPI{DPI: trimDPI, Page: page})
	if err != nil {
		return trimInfo{}, err
	}
	defer resp.Cleanup()

	img := resp.Result.Image
	W, H := img.Rect.Dx(), img.Rect.Dy()
	if W <= 0 || H <= 0 || img.Stride < W*4 {
		return trimInfo{}, errors.New("渲染结果为空")
	}
	// 渲染尺寸的宽高比必须与页面显示尺寸一致（含旋转），否则放弃裁切以防误裁。
	expAspect := src.w / src.h
	gotAspect := float64(W) / float64(H)
	if math.Abs(gotAspect-expAspect)/expAspect > 0.03 {
		return trimInfo{}, fmt.Errorf("渲染尺寸 %d×%d 与页面显示尺寸 %.1f×%.1f 不一致", W, H, src.w, src.h)
	}

	top := 0
	for ; top < H; top++ {
		if rowHasInk(img.Pix, img.Stride, top, W) {
			break
		}
	}
	if top == H {
		return trimInfo{blank: true, ok: true}, nil
	}
	bottom := H - 1
	for ; bottom >= 0; bottom-- {
		if rowHasInk(img.Pix, img.Stride, bottom, W) {
			break
		}
	}

	// 像素行 → pt
	topTrim := float64(top) * src.h / float64(H)
	bottomTrim := float64(H-1-bottom) * src.h / float64(H)
	origTop := topTrim
	if topTrim > 0 {
		topTrim = math.Max(0, topTrim-trimPadPt)
	}
	if bottomTrim > 0 {
		bottomTrim = math.Max(0, bottomTrim-trimPadPt)
	}
	if topTrim+bottomTrim >= src.h-0.5 {
		return trimInfo{blank: true, ok: true}, nil
	}
	return trimInfo{top: topTrim, bottom: bottomTrim, origTop: origTop, ok: true}, nil
}

// ---------------------------------------------------------------------------
// 核心转换
// ---------------------------------------------------------------------------

type srcPage struct {
	pageNr int
	dict   types.Dict
	inh    *model.InheritedPageAttrs
	w, h   float64 // 旋转后的显示宽高（pt）
}

type placement struct {
	dest   types.Rectangle // 目标矩形（输出页面坐标，原点在左下角）
	drawnW float64
	drawnH float64
	sx, sy float64 // 源显示区域 → 目标矩形的缩放
	v0     float64 // 源页面显示区域底部被裁掉的高度（pt），用于纵向平移
	active bool    // 是否参与拼接（空白页会被跳过）
}

type convertResult struct {
	inputPages  int
	outputPages int // 实际参与拼接的页数（跳过空白页后）
	pageW       float64
	pageH       float64
	outPath     string
	trimmed     bool    // 是否成功启用自动裁白边
	blankPages  int     // 跳过的空白页数
	marginUsed  float64 // 实际使用的四周留白
	autoMargin  bool    // 留白是否来自默认的「原文档上边距」
}

// fileLooksEncrypted 通过扫描文件头尾的 trailer / xref 字典，判断是否存在 /Encrypt 项。
// PDF 的加密字典一定位于 trailer 或交叉引用流字典中（文件开头或结尾附近）。
func fileLooksEncrypted(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return false
	}
	size := st.Size()
	const headN = 16384
	const tailN = 262144
	var buf []byte
	h := make([]byte, headN)
	if n, _ := f.ReadAt(h, 0); n > 0 {
		buf = append(buf, h[:n]...)
	}
	if size > headN {
		start := size - tailN
		if start < headN {
			start = headN
		}
		t := make([]byte, size-start)
		if n, _ := f.ReadAt(t, start); n > 0 {
			buf = append(buf, t[:n]...)
		}
	}
	key := []byte("/Encrypt")
	idx := 0
	for {
		i := bytes.Index(buf[idx:], key)
		if i < 0 {
			return false
		}
		j := idx + i + len(key)
		// 排除 /EncryptMetadata 这类更长的名字，并确认后面跟的是字典或间接引用
		rest := buf[j:]
		k := 0
		for k < len(rest) && (rest[k] == ' ' || rest[k] == '\n' || rest[k] == '\r' || rest[k] == '\t' || rest[k] == 0) {
			k++
		}
		rest = rest[k:]
		if bytes.HasPrefix(rest, []byte("<<")) {
			return true
		}
		// 间接引用形式：数字 空格 数字 空格 R
		p := 0
		d1 := 0
		for p < len(rest) && rest[p] >= '0' && rest[p] <= '9' {
			p++
			d1++
		}
		s := p
		for p < len(rest) && rest[p] == ' ' {
			p++
		}
		d2 := 0
		for p < len(rest) && rest[p] >= '0' && rest[p] <= '9' {
			p++
			d2++
		}
		for p < len(rest) && rest[p] == ' ' {
			p++
		}
		if d1 > 0 && d2 > 0 && s > 0 && p < len(rest) && rest[p] == 'R' {
			return true
		}
		idx = j
	}
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

func convert(c context.Context, inputs []string, opt options) (*convertResult, error) {
	// 1. 检查输入
	absInputs := make([]string, len(inputs))
	for i, in := range inputs {
		st, err := os.Stat(in)
		if err != nil {
			return nil, fmt.Errorf("文件不存在: %s", in)
		}
		if st.IsDir() {
			return nil, fmt.Errorf("输入的是文件夹而不是 PDF 文件: %s", in)
		}
		abs, err := filepath.Abs(in)
		if err != nil {
			return nil, err
		}
		absInputs[i] = abs
	}

	outPath := opt.outPath
	if outPath == "" {
		base := absInputs[0]
		ext := filepath.Ext(base)
		outPath = strings.TrimSuffix(base, ext) + "_single.pdf"
	}
	for _, in := range absInputs {
		if samePath(in, outPath) {
			return nil, fmt.Errorf("输出路径不能与输入文件相同: %s", outPath)
		}
	}

	conf := model.NewDefaultConfiguration()

	// 2. 处理加密文件：先解密到临时明文 PDF 再处理（输出为不加密 PDF）
	encFlags := make([]bool, len(absInputs))
	anyEncrypted := false
	for i, p := range absInputs {
		encFlags[i] = fileLooksEncrypted(p)
		if encFlags[i] {
			anyEncrypted = true
		}
	}

	// 3. 多个输入先合并到一个临时 PDF
	srcFile := absInputs[0]
	if len(absInputs) > 1 {
		if anyEncrypted {
			for i, p := range absInputs {
				if encFlags[i] {
					return nil, fmt.Errorf("输入文件已加密，暂不支持直接合并加密 PDF，请先解除密码保护: %s", filepath.Base(p))
				}
			}
		}
		tmpF, err := os.CreateTemp("", "pdf2singlepage-merge-*.pdf")
		if err != nil {
			return nil, fmt.Errorf("创建临时文件失败: %w", err)
		}
		mergeFile := tmpF.Name()
		_ = tmpF.Close()
		_ = os.Remove(mergeFile)
		defer os.Remove(mergeFile)
		if err := api.MergeCreateFile(c, absInputs, mergeFile, false, conf); err != nil {
			return nil, fmt.Errorf("合并输入 PDF 失败: %v", friendlyPDFError(err))
		}
		srcFile = mergeFile
	} else if encFlags[0] {
		decF, err := os.CreateTemp("", "pdf2singlepage-dec-*.pdf")
		if err != nil {
			return nil, fmt.Errorf("创建临时文件失败: %w", err)
		}
		decFile := decF.Name()
		_ = decF.Close()
		_ = os.Remove(decFile)
		defer os.Remove(decFile)

		confPW := model.NewDefaultConfiguration()
		confPW.UserPW = opt.password
		confPW.OwnerPW = opt.password
		if err := api.DecryptFile(c, absInputs[0], decFile, confPW); err != nil {
			low := strings.ToLower(err.Error())
			switch {
			case strings.Contains(low, "not encrypted"):
				return nil, fmt.Errorf("该 PDF 已加密，但其加密格式暂不支持自动解密，请先用其他工具解除密码保护（%v）", err)
			case opt.password == "":
				return nil, fmt.Errorf("PDF 已加密，请使用 --password 提供打开密码，或先解除密码保护（%v）", err)
			default:
				return nil, fmt.Errorf("解密 PDF 失败：密码错误或加密方式不受支持（%v）", err)
			}
		}
		srcFile = decFile
	}

	// 4. 读取 PDF
	ctxDoc, err := api.ReadContextFile(c, srcFile)
	if err != nil {
		return nil, fmt.Errorf("无法读取 PDF: %v", friendlyPDFError(err))
	}
	if ctxDoc.PageCount <= 0 {
		return nil, errors.New("PDF 中没有页面")
	}
	n := ctxDoc.PageCount
	xref := ctxDoc.XRefTable

	// 4. 第一遍：解析每页页面字典与显示尺寸
	srcs := make([]srcPage, 0, n)
	for nr := 1; nr <= n; nr++ {
		d, _, inh, err := xref.PageDict(c, nr, true)
		if err != nil || d == nil {
			return nil, fmt.Errorf("解析第 %d 页失败: %v", nr, err)
		}
		cb, err := pageBox(inh)
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: %v", nr, err)
		}
		rot := normalizeRotation(inh.Rotate)
		rb := rotatedBox(cb, rot)
		srcs = append(srcs, srcPage{
			pageNr: nr,
			dict:   d,
			inh:    inh,
			w:      rb.Width(),
			h:      rb.Height(),
		})
	}

	// 4.5 默认自动裁去每页上下空白：让相邻两页内容紧贴（页间无空白），
	//     最终页的上、下留白只由 --margin 决定，保持对称一致。
	trims := make([]trimInfo, n)
	trimmed := false
	if opt.trim {
		ti, terr := measureVerticalTrims(srcFile, srcs)
		if terr != nil {
			fmt.Fprintf(os.Stderr, "提示: 自动裁去页边空白不可用（%v），已按每页原始尺寸拼接；可用 --no-trim 关闭此提示。\n", terr)
		} else {
			trims = ti
			trimmed = true
		}
	}

	// 4.6 计算参与拼接的有效页面高度（裁切后），并跳过完全空白的页面
	effH := make([]float64, n)
	active := make([]bool, n)
	activeN := 0
	blankPages := 0
	for i := range srcs {
		if trims[i].blank {
			blankPages++
			continue
		}
		th := srcs[i].h - trims[i].top - trims[i].bottom
		if th <= 0.5 {
			blankPages++
			continue
		}
		active[i] = true
		effH[i] = th
		activeN++
	}
	if activeN == 0 {
		return nil, errors.New("所有页面均为空白，没有可拼接的内容")
	}

	// 5. 计算整体布局
	// 默认留白：取原文档第一页（第一个非空白页）的原始上边距，使最终页上下留白与原文档一致。
	m := opt.marginPt
	autoMargin := false
	if !opt.marginSet {
		autoMargin = true
		m = 0
		if trimmed {
			for i := range srcs {
				if active[i] {
					m = trims[i].origTop
					break
				}
			}
		}
	}
	gap := opt.gapPt
	scaledW := make([]float64, n)
	scaledH := make([]float64, n)
	maxW := 0.0
	for i := range srcs {
		if !active[i] {
			continue
		}
		scaledW[i] = srcs[i].w * opt.scale
		scaledH[i] = effH[i] * opt.scale
		if scaledW[i] > maxW {
			maxW = scaledW[i]
		}
	}

	var contentW float64
	if opt.widthPt > 0 {
		contentW = opt.widthPt - 2*m
		if contentW <= 1 {
			return nil, fmt.Errorf("页宽 %.1f pt 太小（左右留白共 %.1f pt）", opt.widthPt, 2*m)
		}
	} else {
		contentW = maxW
	}

	drawnW := make([]float64, n)
	drawnH := make([]float64, n)
	totalH := 2*m + gap*float64(activeN-1)
	for i := range srcs {
		if !active[i] {
			continue
		}
		dw, dh := scaledW[i], scaledH[i]
		if dw > contentW+1e-6 {
			f := contentW / dw
			dw *= f
			dh *= f
		}
		drawnW[i] = dw
		drawnH[i] = dh
		totalH += dh
	}
	pageW := contentW + 2*m

	places := make([]placement, n)
	cursor := 0.0 // 从顶部向下累计
	for i := range srcs {
		if !active[i] {
			continue
		}
		top := totalH - m - cursor
		dw, dh := drawnW[i], drawnH[i]
		var x float64
		switch opt.align {
		case "left":
			x = m
		case "right":
			x = m + contentW - dw
		default:
			x = m + (contentW-dw)/2
		}
		dest := types.NewRectangle(x, top-dh, x+dw, top)
		places[i] = placement{
			dest:   *dest,
			drawnW: dw,
			drawnH: dh,
			sx:     dw / srcs[i].w,
			sy:     dh / effH[i],
			v0:     trims[i].bottom,
			active: true,
		}
		cursor += dh + gap
	}

	// 6. 第二遍：把每页内容封装为 Form XObject，并生成单页内容流
	var buf bytes.Buffer
	forms := types.NewDict()
	for i := range srcs {
		pl := places[i]
		if !pl.active {
			continue
		}
		src := &srcs[i]
		content, err := xref.PageContent(src.dict, src.pageNr)
		hasContent := true
		if err != nil {
			if errors.Is(err, model.ErrNoContent) {
				hasContent = false
			} else {
				return nil, fmt.Errorf("读取第 %d 页内容失败: %v", src.pageNr, err)
			}
		}
		if !hasContent {
			continue
		}

		cb, err := pageBox(src.inh)
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: %v", src.pageNr, err)
		}
		rotNorm := normalizeRotation(src.inh.Rotate)
		cb = rotatedBox(cb, rotNorm)
		if src.inh.Rotate != 0 {
			prefix := model.ContentBytesForPageRotation(src.inh.Rotate, cb.Width(), cb.Height())
			content = append(prefix, content...)
		}

		res := src.inh.Resources
		if res == nil {
			res = types.NewDict()
		}
		resRef, err := xref.IndRefForNewObject(res)
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: 保存资源字典失败: %v", src.pageNr, err)
		}

		contentCopy := append([]byte(nil), content...)
		sd, err := xref.NewStreamDictForBuf(contentCopy)
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: 创建 Form XObject 失败: %v", src.pageNr, err)
		}
		sd.Dict["Type"] = types.Name("XObject")
		sd.Dict["Subtype"] = types.Name("Form")
		sd.Dict["BBox"] = cb.Array()
		sd.Dict["Matrix"] = types.NewNumberArray(1, 0, 0, 1, -cb.LL.X, -cb.LL.Y)
		sd.Dict["Resources"] = *resRef
		if err := sd.Encode(); err != nil {
			return nil, fmt.Errorf("第 %d 页: 编码 Form XObject 失败: %v", src.pageNr, err)
		}
		formRef, err := xref.IndRefForNewObject(*sd)
		if err != nil {
			return nil, fmt.Errorf("第 %d 页: 保存 Form XObject 失败: %v", src.pageNr, err)
		}

		formName := fmt.Sprintf("Fm%d", src.pageNr)
		forms.Insert(formName, *formRef)
		// 裁掉底部 v0 与顶部空白后，把剩余内容区域精确铺进目标矩形；
		// 当前坐标系（cm 之后）以页面显示尺寸为单位，裁剪框取 [0, v0, w, 有效高度]，
		// 确保页边空白区域（如整页白底矩形）不会盖到相邻页内容。
		fmt.Fprintf(&buf, "q %.6f 0 0 %.6f %.4f %.4f cm 0 %.4f %.4f %.4f re W n /%s Do Q\n",
			pl.sx, pl.sy, pl.dest.LL.X, pl.dest.LL.Y-pl.v0*pl.sy,
			trims[i].bottom, srcs[i].w, effH[i], formName)
	}

	// 7. 组装新的单页页面树
	mediaBox := types.RectForDim(pageW, totalH)
	pagesDict := types.Dict{
		"Type":     types.Name("Pages"),
		"Count":    types.Integer(0),
		"MediaBox": mediaBox.Array(),
	}
	pagesIndRef, err := xref.IndRefForNewObject(pagesDict)
	if err != nil {
		return nil, fmt.Errorf("创建页面树失败: %v", err)
	}

	resourceDict := types.Dict{"XObject": forms}
	resIndRef, err := xref.IndRefForNewObject(resourceDict)
	if err != nil {
		return nil, fmt.Errorf("创建页面资源字典失败: %v", err)
	}

	contentSD, err := xref.NewStreamDictForBuf(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("创建内容流失败: %v", err)
	}
	if err := contentSD.Encode(); err != nil {
		return nil, fmt.Errorf("编码内容流失败: %v", err)
	}
	contentsIndRef, err := xref.IndRefForNewObject(*contentSD)
	if err != nil {
		return nil, fmt.Errorf("保存内容流失败: %v", err)
	}

	pageDict := types.Dict{
		"Type":      types.Name("Page"),
		"Parent":    *pagesIndRef,
		"MediaBox":  mediaBox.Array(),
		"Resources": *resIndRef,
		"Contents":  *contentsIndRef,
	}
	pageIndRef, err := xref.IndRefForNewObject(pageDict)
	if err != nil {
		return nil, fmt.Errorf("创建页面失败: %v", err)
	}
	if err := xref.SetValid(*pageIndRef); err != nil {
		return nil, fmt.Errorf("保存页面失败: %v", err)
	}
	if err := model.AppendPageTree(pageIndRef, 1, pagesDict); err != nil {
		return nil, fmt.Errorf("更新页面树失败: %v", err)
	}
	rootDict, err := xref.Catalog()
	if err != nil {
		return nil, fmt.Errorf("读取文档目录失败: %v", err)
	}
	rootDict.Update("Pages", *pagesIndRef)
	ctxDoc.PageCount = 1

	// 8. 写入输出文件（先写临时文件，优化后原子替换）
	outDir := filepath.Dir(outPath)
	if outDir != "" && outDir != "." {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, fmt.Errorf("无法创建输出目录: %v", err)
		}
	}
	tmpA, err := os.CreateTemp(outDir, ".pdf2singlepage-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("无法在输出目录创建临时文件: %v", err)
	}
	tmpAName := tmpA.Name()
	_ = tmpA.Close()
	_ = os.Remove(tmpAName)
	defer os.Remove(tmpAName)

	if err := api.WriteContextFile(c, ctxDoc, tmpAName); err != nil {
		return nil, fmt.Errorf("写入 PDF 失败: %v", err)
	}

	// 尝试优化（清理不再引用的旧页面对象等），失败则使用未优化文件
	finalTmp := tmpAName
	if tmpF, err := os.CreateTemp(outDir, ".pdf2singlepage-opt-*.tmp"); err == nil {
		tmpBName := tmpF.Name()
		_ = tmpF.Close()
		_ = os.Remove(tmpBName)
		defer os.Remove(tmpBName)
		if err := api.OptimizeFile(c, tmpAName, tmpBName, conf, nil); err == nil {
			finalTmp = tmpBName
		}
	}
	if err := os.Rename(finalTmp, outPath); err != nil {
		return nil, fmt.Errorf("保存输出文件失败: %v", err)
	}
	if finalTmp != tmpAName {
		_ = os.Remove(tmpAName)
	}

	return &convertResult{
		inputPages:  n,
		outputPages: activeN,
		pageW:       pageW,
		pageH:       totalH,
		outPath:     outPath,
		trimmed:     trimmed,
		blankPages:  blankPages,
		marginUsed:  m,
		autoMargin:  autoMargin,
	}, nil
}

func friendlyPDFError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "password") || strings.Contains(low, "encrypted") || strings.Contains(low, "decrypt") {
		return fmt.Errorf("%s（PDF 可能已加密，请先解除密码保护）", msg)
	}
	return err
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB"}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), units[exp])
}

// ---------------------------------------------------------------------------
// 主流程
// ---------------------------------------------------------------------------

func run() int {
	api.DisableConfigDir()

	opt, inputs, showHelp, showVersion, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n\n%s", err, usageText)
		return 2
	}
	if showHelp {
		fmt.Print(usageText)
		return 0
	}
	if showVersion {
		fmt.Printf("pdf2singlepage %s\n", version)
		return 0
	}
	if len(inputs) == 0 {
		if consoleProcessCount() > 0 {
			fmt.Print("请将 PDF 文件拖入本窗口，或输入文件路径后按回车：")
			reader := bufio.NewReader(os.Stdin)
			line, _ := reader.ReadString('\n')
			line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), `"`))
			if line != "" {
				inputs = []string{line}
			}
		}
		if len(inputs) == 0 {
			fmt.Print(usageText)
			return 2
		}
	}
	if err := validateOptions(opt); err != nil {
		fmt.Fprintf(os.Stderr, "参数错误: %v\n", err)
		return 2
	}

	start := time.Now()
	res, err := convert(context.Background(), inputs, opt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "失败: %v\n", err)
		return 1
	}
	st, _ := os.Stat(res.outPath)
	var size int64
	if st != nil {
		size = st.Size()
	}
	absOut, _ := filepath.Abs(res.outPath)
	fmt.Printf("输出: %s\n", absOut)
	fmt.Printf("完成: %d 页拼为 1 页 | 页面 %.1f × %.1f pt（%.0f × %.0f mm）| %s | 用时 %.1fs\n",
		res.outputPages, res.pageW, res.pageH,
		res.pageW*25.4/72, res.pageH*25.4/72, formatBytes(size), time.Since(start).Seconds())
	if res.trimmed {
		srcNote := "--margin"
		if res.autoMargin {
			srcNote = "默认=原文档第一页上边距"
		}
		fmt.Printf("排版: 已自动裁去每页上下空白，页间无空白间距；最终页上下留白各 %.1f pt（%s）\n", res.marginUsed, srcNote)
		if res.blankPages > 0 {
			fmt.Printf("      已跳过 %d 个空白页\n", res.blankPages)
		}
	}
	if res.pageH > 14400 {
		fmt.Fprintln(os.Stderr, "提示: 输出页高超过 200 英寸（14400 pt，PDF 规范建议上限），部分阅读器显示可能较慢或异常；可减小 --scale 或 --gap。")
	}
	return 0
}

func main() {
	setConsoleUTF8()
	code := run()
	// 双击或拖拽到 exe 启动时，窗口会在结束后立即关闭，这里暂停以便查看结果
	if consoleProcessCount() == 1 {
		fmt.Print("\n按回车键退出...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(code)
}
