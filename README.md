# 轻简历（LiteCV）

轻量、单文件的在线简历。打开 HTML 即可浏览，在浏览器内直接编辑、更换照片并导出，无需后端与构建工具。

**在线地址：<https://frcoder-lh.github.io/LiteCV>**

## 使用方式

1. **在线使用**：直接打开 <https://frcoder-lh.github.io/LiteCV>，点击「开始使用」即可。
2. **本地使用**：下载工作台文件 `LiteCV · 轻简历.html`，双击用浏览器打开（推荐 Chrome / Edge）。

## 编辑方式

1. **直接编辑 HTML**：在在线页面或本地打开的 HTML 中点击「编辑」，修改文字、更换头像，完成后点击「完成编辑」退出即可。
2. **Markdown 中转**：导出 MD → 用任意编辑器或 AI 修改 → 再导入页面（也可以把 `.md` 文件直接拖进页面）。

## 保存方式

| 方式 | 适用场景 | 说明 |
| --- | --- | --- |
| 下载工作台 | 继续维护 | 保存可编辑的 HTML 工作台（优先直接写回原文件，否则下载副本） |
| 导出 HTML | 发布分享 | 纯展示 HTML，去除工具条、脚本与编辑能力，适合托管分享 |
| MD | 用 AI 或编辑器修改 | 纯文本，便于版本管理，也可再次导入还原 |
| PDF | 投递简历 | 通过「导入 / 导出 → 导出 PDF」调起打印，在打印对话框中另存为 PDF，A4 排版直接发送 |

## 特性

- **单文件零依赖**：CSS、JavaScript 全部内联，离线可用，无任何外部资源请求。
- **浏览 / 编辑双模式**：默认浏览态防止误触；进入编辑模式后可直接修改文字内容。
- **头像本地缓存**：编辑模式下点击头像即可更换照片，图片保存在浏览器 `localStorage` 中，并按页面路径隔离，互不覆盖。
- **Markdown 双向互通**：支持导出、导入 `.md`，也支持拖拽导入。
- **SEO 友好**：工作台内置自身标题、描述与 `WebApplication` 结构化数据；「导出 HTML」生成的纯展示简历会按当前内容写入个人标题、描述、关键词与 `Person` 结构化数据。
- **响应式排版**：适配桌面与移动端浏览及打印。

## 目录结构

| 文件 | 说明 |
| --- | --- |
| `index.html` | 产品官网首页，介绍 LiteCV 的功能特性、使用流程与文件格式；「开始使用」指向工作台，并链接到示例 PDF / MD |
| `LiteCV · 轻简历.html` | LiteCV 工作台（内含示例简历，页面标题「LiteCV · 工作台」），单文件内联样式与脚本，可编辑并导出 |
| `samples/LiteCV · 李慕珵 - AI 全栈工程师 · 简历.html` | 由工作台「导出 HTML」生成的纯展示版简历（无工具条与脚本，仅保留样式和 `Person` 结构化数据） |
| `samples/LiteCV · 李慕珵 - AI 全栈工程师 · 简历.md` | 简历的 Markdown 版本，便于纯文本维护或交给 AI 编辑 |
| `samples/LiteCV · 李慕珵 - AI 全栈工程师 · 简历.pdf` | 工作台导出的原始 PDF（A4 两页） |
| `samples/LiteCV · 李慕珵 - AI 全栈工程师 · 简历_single.pdf` | 上述 PDF 对应的单页版（不分页长页，一页装下全部内容） |
| `pdf2singlepage/` | 多页 PDF 合并为一页的命令行工具（Go 源码、Windows 可执行文件、说明文档与示例） |
| `html2singlepdf/` | HTML 转一页 PDF 的命令行工具（Go 源码、Windows 可执行文件、说明文档与示例） |

## 将多页pdf合并为一页pdf（pdf2singlepage）

简历导出后如果分成多页，可以用 `pdf2singlepage/` 里的独立命令行工具把多页 PDF **纵向拼接为一页**：不分页、页高自适应，输出仍是矢量 PDF，文字可选中、可搜索。

- **自动裁白边**：裁去每页上下空白，相邻两页内容紧贴；四周留白默认取原文档第一页的上边距，上下一致（可用 `--margin` 指定，设为 `0` 贴边）。
- **多文件合并**：一次传入多个 PDF，按顺序首尾相接拼成一页。
- **常用调节**：`-w` 固定页宽、`--scale` 整体缩放、`--gap` 页间距、`--align` 水平对齐、`--no-trim` 保留原始尺寸不裁切。
- **加密文档**：支持用 `--password` 打开加密 PDF（输出为无密码 PDF）。

```powershell
# 在 pdf2singlepage 目录下执行；默认在同目录生成「文件名_single.pdf」
.\pdf2singlepage.exe 简历.pdf

# 指定输出路径，并设置四周留白 20pt、页间距 10pt
.\pdf2singlepage.exe --margin 20 --gap 10 -o D:\out\简历_单页.pdf 简历.pdf

# 多个 PDF 按顺序合并拼成一页
.\pdf2singlepage.exe 附件1.pdf 附件2.pdf
```

也可以把 PDF 直接拖到 `pdf2singlepage.exe` 图标上使用。完整参数、排版规则与自行编译方法见 [`pdf2singlepage/README.md`](pdf2singlepage/README.md)。

## 将 HTML 转为一页 PDF（html2singlepdf）

`html2singlepdf/` 里的独立命令行工具把 HTML 直接转成**一页 PDF**：页高随内容自适应、不分页，上下边距默认各 10mm，输出为矢量 PDF，文字可选中、可搜索。

- **默认版式**：页宽 595.3pt（A4 宽 210mm），上下边距各 10mm（约 28.3pt）；网页自带的 `@page` 边距/纸张尺寸会被移除，以工具参数为准。
- **常用调节**：`-w` 页宽、`--margin-top` / `--margin-bottom` 上下边距、`--margin` 四边边距、`--scale` 整体缩放、`--wait` 等待异步渲染。
- **使用本机浏览器**：调用本机 Chrome / Edge 无头渲染，支持现代 CSS、图片与字体。

```powershell
# 在 html2singlepdf 目录下执行；默认在同目录生成「文件名_single.pdf」
.\html2singlepdf.exe 简历.html

# 指定输出路径，并设置上下边距各 40pt
.\html2singlepdf.exe --margin-top 40 --margin-bottom 40 -o D:\out\简历_单页.pdf 简历.html
```

也可以把 HTML 文件直接拖到 `html2singlepdf.exe` 图标上使用。完整参数、排版规则与自行编译方法见 [`html2singlepdf/README.md`](html2singlepdf/README.md)。

## 两个单页工具怎么选

| 已有文件 | 推荐工具 | 说明 |
| --- | --- | --- |
| 工作台 HTML（`LiteCV · 轻简历.html` 或导出 HTML） | `html2singlepdf` | 一步直接生成单页 PDF，无需先打印 |
| 已导出的多页 PDF（如 `samples/…简历.pdf`） | `pdf2singlepage` | 把现成 PDF 的各页纵向拼成一页 |

`samples/…简历_single.pdf` 即单页版的示例结果，可直接与两页的 `…简历.pdf` 对比查看效果。