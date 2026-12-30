#!/usr/bin/env python3
"""Generate curated official demo samples + manifest.json for preview.rungos.cn demo_mode.

Usage:
  python3 scripts/generate_demo_samples.py --out demo-samples
"""

import argparse
import json
import os
import subprocess
import tempfile
import zipfile
from pathlib import Path


def write_zip(path: Path, entries: dict[str, bytes | str]) -> None:
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        for name, data in entries.items():
            raw = data.encode("utf-8") if isinstance(data, str) else data
            zf.writestr(name, raw)


def make_minimal_two_page_pdf() -> bytes:
    """Create a valid 2-page PDF with Helvetica text (zero external dependencies)."""
    objects = [
        "<< /Type /Catalog /Pages 2 0 R >>",
        "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
        "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> >> /Contents 6 0 R >>",
        "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>",
        "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
        None,  # 6
        None,  # 7
    ]
    stream1 = (
        "BT /F1 22 Tf 60 760 Td (mashu Document Preview - Page 1) Tj "
        "0 -36 Td /F1 13 Tf (Enterprise multi-format self-hosted document preview engine.) Tj "
        "0 -24 Td (Supports PDF vector rendering, image-stream read-only mode, watermark & postMessage.) Tj "
        "0 -24 Td (Try switching to Page 2 or toggling dark mode via the toolbar above.) Tj ET"
    ).encode("ascii")
    stream2 = (
        "BT /F1 22 Tf 60 760 Td (mashu Document Preview - Page 2) Tj "
        "0 -36 Td /F1 13 Tf (Security Highlights:) Tj "
        "0 -24 Td (- HMAC-signed allowDownload / allowPrint / allowCopy policies) Tj "
        "0 -24 Td (- Multi-line custom watermark with dynamic {{time}} and MutationObserver guard) Tj "
        "0 -24 Td (- Interactive password unlock with brute-force rate limiting) Tj ET"
    ).encode("ascii")
    objects[5] = f"<< /Length {len(stream1)} >>\nstream\n{stream1.decode('ascii')}\nendstream"
    objects[6] = f"<< /Length {len(stream2)} >>\nstream\n{stream2.decode('ascii')}\nendstream"

    out = bytearray(b"%PDF-1.4\n")
    offsets = []
    for idx, obj in enumerate(objects, start=1):
        offsets.append(len(out))
        out.extend(f"{idx} 0 obj\n{obj}\nendobj\n".encode("ascii"))
    xref_pos = len(out)
    out.extend(f"xref\n0 {len(objects)+1}\n0000000000 65535 f \n".encode("ascii"))
    for off in offsets:
        out.extend(f"{off:010d} 00000 n \n".encode("ascii"))
    out.extend(
        f"trailer\n<< /Size {len(objects)+1} /Root 1 0 R >>\nstartxref\n{xref_pos}\n%%EOF\n".encode("ascii")
    )
    return bytes(out)


def make_docx(path: Path) -> None:
    content_types = """<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>"""
    rels = """<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>"""
    doc = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:rPr><w:b/><w:sz w:val="36"/></w:rPr><w:t>mashu-filepreview 在线文档预览说明</w:t></w:r></w:p>
    <w:p><w:r><w:t>本文件为在线演示 Word (.docx) 样本，经由服务端 LibreOffice 无头转换并校验后提供高清矢量 PDF 或逐页图片流预览。</w:t></w:r></w:p>
    <w:p><w:r><w:b/><w:t>一、核心特性</w:t></w:r></w:p>
    <w:p><w:r><w:t>1. 基于 MIT 协议开源，支持 60+ 办公、版式、工程图纸、压缩包、流程图与音视频格式，同源零外链渲染。</w:t></w:r></w:p>
    <w:p><w:t></w:t><w:r><w:t>2. 支持 HMAC 签名的防泄密权限控制（下载/打印/复制）、多行动态时间戳水印与 iframe postMessage 双向通信。</w:t></w:r></w:p>
    <w:p><w:r><w:t>3. 支持加密 PDF / OOXML / 压缩包前端交互式输密解锁，密码仅在内存单次使用不落盘。</w:t></w:r></w:p>
    <w:sectPr><w:pgSz w:w="11906" w:h="16838"/></w:sectPr>
  </w:body>
</w:document>"""
    write_zip(path, {
        "[Content_Types].xml": content_types,
        "_rels/.rels": rels,
        "word/document.xml": doc,
    })


def make_xlsx(path: Path) -> None:
    content_types = """<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>"""
    rels = """<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>"""
    wb = """<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="季度经营汇总" sheetId="1" r:id="rId1"/>
    <sheet name="格式支持清单" sheetId="2" r:id="rId2"/>
  </sheets>
</workbook>"""
    wb_rels = """<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>
</Relationships>"""
    sheet1 = """<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetViews><sheetView tabSelected="1" workbookViewId="0"><pane ySplit="2" topLeftCell="A3" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>
  <sheetData>
    <row r="1"><c r="A1" t="inlineStr"><is><t>2026 年度业务预览量季度汇总表（支持合并单元格与冻结表头）</t></is></c></row>
    <row r="2">
      <c r="A2" t="inlineStr"><is><t>业务部门</t></is></c>
      <c r="B2" t="inlineStr"><is><t>Q1 预览量</t></is></c>
      <c r="C2" t="inlineStr"><is><t>Q2 预览量</t></is></c>
      <c r="D2" t="inlineStr"><is><t>Q3 预览量</t></is></c>
      <c r="E2" t="inlineStr"><is><t>平均耗时(ms)</t></is></c>
    </row>
    <row r="3">
      <c r="A3" t="inlineStr"><is><t>企业 OA 协同</t></is></c>
      <c r="B3"><v>12840</v></c><c r="C3"><v>16920</v></c><c r="D3"><v>21450</v></c><c r="E3"><v>145</v></c>
    </row>
    <row r="4">
      <c r="A4" t="inlineStr"><is><t>招投标与法务合同</t></is></c>
      <c r="B4"><v>8420</v></c><c r="C4"><v>10310</v></c><c r="D4"><v>13890</v></c><c r="E4"><v>188</v></c>
    </row>
    <row r="5">
      <c r="A5" t="inlineStr"><is><t>工程图纸与档案库</t></is></c>
      <c r="B5"><v>4910</v></c><c r="C5"><v>6280</v></c><c r="D5"><v>7840</v></c><c r="E5"><v>210</v></c>
    </row>
    <row r="6">
      <c r="A6" t="inlineStr"><is><t>合计</t></is></c>
      <c r="B6"><v>26170</v></c><c r="C6"><v>33510</v></c><c r="D6"><v>43180</v></c><c r="E6"><v>181</v></c>
    </row>
  </sheetData>
  <mergeCells count="1"><mergeCell ref="A1:E1"/></mergeCells>
</worksheet>"""
    sheet2 = """<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row r="1">
      <c r="A1" t="inlineStr"><is><t>类别</t></is></c>
      <c r="B1" t="inlineStr"><is><t>典型格式</t></is></c>
      <c r="C1" t="inlineStr"><is><t>渲染方式</t></is></c>
    </row>
    <row r="2">
      <c r="A2" t="inlineStr"><is><t>办公表格</t></is></c>
      <c r="B2" t="inlineStr"><is><t>xlsx / xls / csv / et / ods</t></is></c>
      <c r="C2" t="inlineStr"><is><t>只读单元格网格 + 一键切换原样 PDF</t></is></c>
    </row>
    <row r="3">
      <c r="A3" t="inlineStr"><is><t>工程图纸</t></is></c>
      <c r="B3" t="inlineStr"><is><t>dwg / dxf</t></is></c>
      <c r="C3" t="inlineStr"><is><t>纯 Go 矢量解析 + Canvas 60fps 图层交互</t></is></c>
    </row>
  </sheetData>
</worksheet>"""
    write_zip(path, {
        "[Content_Types].xml": content_types,
        "_rels/.rels": rels,
        "xl/workbook.xml": wb,
        "xl/_rels/workbook.xml.rels": wb_rels,
        "xl/worksheets/sheet1.xml": sheet1,
        "xl/worksheets/sheet2.xml": sheet2,
    })


def make_dxf(path: Path) -> None:
    dxf = "\n".join([
        "0", "SECTION", "2", "HEADER",
        "9", "$DWGCODEPAGE", "3", "ANSI_936",
        "0", "ENDSEC",
        "0", "SECTION", "2", "TABLES",
        "0", "TABLE", "2", "LAYER",
        "0", "LAYER", "2", "结构轮廓", "70", "0", "62", "7", "6", "CONTINUOUS",
        "0", "LAYER", "2", "中心轴线", "70", "0", "62", "1", "6", "CENTER",
        "0", "LAYER", "2", "尺寸标注", "70", "0", "62", "3", "6", "CONTINUOUS",
        "0", "ENDTAB",
        "0", "ENDSEC",
        "0", "SECTION", "2", "ENTITIES",
        # Outer frame
        "0", "LWPOLYLINE", "8", "结构轮廓", "90", "4", "70", "1",
        "10", "0", "20", "0",
        "10", "160", "20", "0",
        "10", "160", "20", "90",
        "10", "0", "20", "90",
        # Inner bridge piers
        "0", "LWPOLYLINE", "8", "结构轮廓", "90", "4", "70", "1",
        "10", "35", "20", "15", "10", "55", "20", "15", "10", "55", "20", "55", "10", "35", "20", "55",
        "0", "LWPOLYLINE", "8", "结构轮廓", "90", "4", "70", "1",
        "10", "105", "20", "15", "10", "125", "20", "15", "10", "125", "20", "55", "10", "105", "20", "55",
        # Arch circle
        "0", "ARC", "8", "结构轮廓", "10", "80", "20", "55", "40", "25", "50", "0", "51", "180",
        # Center axis
        "0", "LINE", "8", "中心轴线", "10", "80", "20", "-5", "11", "80", "21", "95",
        "0", "LINE", "8", "中心轴线", "10", "-5", "20", "45", "11", "165", "21", "45",
        # Bearing circles
        "0", "CIRCLE", "8", "尺寸标注", "10", "45", "20", "35", "40", "6",
        "0", "CIRCLE", "8", "尺寸标注", "10", "115", "20", "35", "40", "6",
        # Labels
        "0", "TEXT", "8", "尺寸标注", "10", "36", "20", "76", "40", "5.5", "1", "MASHU CAD DEMO - BRIDGE PLAN",
        "0", "TEXT", "8", "尺寸标注", "10", "68", "20", "6", "40", "4.0", "1", "SPAN = 160.0m",
        "0", "ENDSEC",
        "0", "EOF",
    ]) + "\n"
    path.write_text(dxf, encoding="utf-8")


def make_ofd(path: Path) -> None:
    ofd_xml = """<?xml version="1.0" encoding="UTF-8"?>
<ofd:OFD xmlns:ofd="http://www.ofdspec.org/2016" DocType="OFD" Version="1.1">
  <ofd:DocBody>
    <ofd:DocInfo>
      <ofd:DocID>mashu-demo-ofd-001</ofd:DocID>
      <ofd:Title>mashu 电子单据演示 (OFD)</ofd:Title>
      <ofd:Author>mashu</ofd:Author>
    </ofd:DocInfo>
    <ofd:DocRoot>Doc_0/Document.xml</ofd:DocRoot>
  </ofd:DocBody>
</ofd:OFD>"""
    doc_xml = """<?xml version="1.0" encoding="UTF-8"?>
<ofd:Document xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:CommonData>
    <ofd:MaxUnitID>20</ofd:MaxUnitID>
    <ofd:PageArea><ofd:PhysicalBox>0 0 210 140</ofd:PhysicalBox></ofd:PageArea>
  </ofd:CommonData>
  <ofd:Pages>
    <ofd:Page ID="1" BaseLoc="Pages/Page_0/Content.xml"/>
  </ofd:Pages>
</ofd:Document>"""
    page_xml = """<?xml version="1.0" encoding="UTF-8"?>
<ofd:Page xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:Area><ofd:PhysicalBox>0 0 210 140</ofd:PhysicalBox></ofd:Area>
  <ofd:Content>
    <ofd:Layer ID="2">
      <ofd:PathObject ID="3" Boundary="12 12 186 116" Stroke="true" Fill="false" LineWidth="0.6">
        <ofd:StrokeColor Value="30 64 175"/>
        <ofd:AbbreviatedData>M 0 0 L 186 0 L 186 116 L 0 116 C</ofd:AbbreviatedData>
      </ofd:PathObject>
      <ofd:TextObject ID="4" Boundary="24 22 160 12" Font="1" Size="6.5">
        <ofd:FillColor Value="15 23 42"/>
        <ofd:TextCode X="0" Y="8">国标版式电子单据演示（OFD 纯 Go 矢量解析）</ofd:TextCode>
      </ofd:TextObject>
      <ofd:TextObject ID="5" Boundary="24 44 160 10" Font="1" Size="4.2">
        <ofd:FillColor Value="51 65 85"/>
        <ofd:TextCode X="0" Y="6">单据编号：MS-2026-1202-0088    开具日期：2026-12-02</ofd:TextCode>
      </ofd:TextObject>
      <ofd:TextObject ID="6" Boundary="24 62 160 10" Font="1" Size="4.2">
        <ofd:FillColor Value="51 65 85"/>
        <ofd:TextCode X="0" Y="6">服务项目：mashu-filepreview 开源在线文档预览引擎（MIT License）</ofd:TextCode>
      </ofd:TextObject>
      <ofd:TextObject ID="7" Boundary="24 80 160 10" Font="1" Size="4.2">
        <ofd:FillColor Value="22 101 52"/>
        <ofd:TextCode X="0" Y="6">状态：已核验 · 支持无级缩放、关键词高亮与安全水印叠加</ofd:TextCode>
      </ofd:TextObject>
    </ofd:Layer>
  </ofd:Content>
</ofd:Page>"""
    write_zip(path, {
        "OFD.xml": ofd_xml,
        "Doc_0/Document.xml": doc_xml,
        "Doc_0/Pages/Page_0/Content.xml": page_xml,
    })


def make_drawio(path: Path) -> None:
    xml = """<mxfile host="mashu-demo">
  <diagram id="arch" name="在线预览架构">
    <mxGraphModel dx="920" dy="540" grid="1" gridSize="10" page="1" pageWidth="820" pageHeight="420">
      <root>
        <mxCell id="0"/>
        <mxCell id="1" parent="0"/>
        <mxCell id="2" value="业务系统前端&#10;(iframe / 浏览器)" style="rounded=1;whiteSpace=wrap;fillColor=#eff6ff;strokeColor=#2563eb;" vertex="1" parent="1">
          <mxGeometry x="40" y="140" width="160" height="70" as="geometry"/>
        </mxCell>
        <mxCell id="3" value="mashu 预览网关&#10;(HMAC 鉴权 / 防泄密策略)" style="rounded=1;whiteSpace=wrap;fillColor=#f0fdf4;strokeColor=#16a34a;" vertex="1" parent="1">
          <mxGeometry x="290" y="140" width="190" height="70" as="geometry"/>
        </mxCell>
        <mxCell id="4" value="多引擎转换与缓存池&#10;(纯 Go / LibreOffice / CAD)" style="rounded=1;whiteSpace=wrap;fillColor=#fefce8;strokeColor=#ca8a04;" vertex="1" parent="1">
          <mxGeometry x="570" y="140" width="190" height="70" as="geometry"/>
        </mxCell>
        <mxCell id="5" value="短时 grant + postMessage" style="edgeStyle=orthogonalEdgeStyle;" edge="1" source="2" target="3" parent="1">
          <mxGeometry relative="1" as="geometry"/>
        </mxCell>
        <mxCell id="6" value="快慢通道解耦" style="edgeStyle=orthogonalEdgeStyle;" edge="1" source="3" target="4" parent="1">
          <mxGeometry relative="1" as="geometry"/>
        </mxCell>
      </root>
    </mxGraphModel>
  </diagram>
</mxfile>"""
    path.write_text(xml, encoding="utf-8")


def make_xmind(path: Path) -> None:
    content = [
        {
            "id": "sheet-1",
            "title": "mashu 能力全景",
            "rootTopic": {
                "id": "root",
                "title": "mashu 文档预览",
                "children": {
                    "attached": [
                        {
                            "id": "n1",
                            "title": "60+ 格式支持",
                            "children": {
                                "attached": [
                                    {"id": "n1a", "title": "Office / WPS / 表格网格"},
                                    {"id": "n1b", "title": "PDF / 图片流 / OFD"},
                                    {"id": "n1c", "title": "CAD / 压缩包 / 音视频"},
                                ]
                            },
                        },
                        {
                            "id": "n2",
                            "title": "安全防泄密",
                            "children": {
                                "attached": [
                                    {"id": "n2a", "title": "HMAC 签名下载/打印/复制权限"},
                                    {"id": "n2b", "title": "多行自定义样式水印 + {{time}}"},
                                    {"id": "n2c", "title": "加密文件交互式输密解锁"},
                                ]
                            },
                        },
                        {
                            "id": "n3",
                            "title": "高效集成",
                            "children": {
                                "attached": [
                                    {"id": "n3a", "title": "iframe postMessage 双向通信"},
                                    {"id": "n3b", "title": "LRU 缓存 + 主动删除 API"},
                                ]
                            },
                        },
                    ]
                },
            },
        }
    ]
    write_zip(path, {"content.json": json.dumps(content, ensure_ascii=False, indent=2)})


def make_archive(path: Path) -> None:
    write_zip(path, {
        "项目文档/快速接入.md": "# mashu 快速接入\n\n支持压缩包多级中文目录浏览，点击右侧文件即可在线钻取预览。\n",
        "项目文档/季度指标.csv": "月份,预览请求数,平均耗时ms,缓存命中率\n10月,18420,132,78.4%\n11月,24910,118,83.2%\n12月,31200,109,86.7%\n",
        "示例代码/embed.go": 'package main\n\nimport "fmt"\n\nfunc main() {\n\tfmt.Println("Hello from mashu preview!")\n}\n',
    })


def make_markdown(path: Path) -> None:
    md = """# mashu-filepreview 开源多格式在线文档预览

> 基于 MIT 协议开源（[GitHub](https://github.com/superhao1126/mashu-filepreview)）· 零插件、同源安全渲染、支持防泄密水印与权限控制的自托管文档预览服务。

## 亮点功能

| 模块 | 能力说明 |
| --- | --- |
| **防泄密权限** | 通过 HMAC 签名控制 `allowDownload`、`allowPrint`、`allowCopy` |
| **动态样式水印** | 支持最多 4 行换行、`{{time}}` 实时时间、`MutationObserver` 防删除 |
| **加密文件输密** | 加密 PDF / OOXML / 压缩包预览页弹窗输密，密码仅在内存单次传递 |
| **iframe 联动** | 标准 `postMessage` 协议支持远程切换主题、跳页、搜索与状态查询 |

## iframe 通信示例

```javascript
// 宿主页向预览 iframe 发送指令
frame.contentWindow.postMessage({
  target: "file-preview",
  action: "setTheme",
  payload: { theme: "dark" },
}, "https://preview.rungos.cn");
```
"""
    path.write_text(md, encoding="utf-8")


def encrypt_pdf_with_go(repo_root: Path, src_pdf: Path, dst_pdf: Path, password: str) -> bool:
    code = f'''package main

import (
\t"context"
\t"github.com/pdfcpu/pdfcpu/pkg/api"
\t"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

func main() {{
\tconf := model.NewDefaultConfiguration()
\tconf.UserPW = {json.dumps(password)}
\tconf.OwnerPW = "mashu-demo-owner"
\tif err := api.EncryptFile(context.Background(), {json.dumps(str(src_pdf))}, {json.dumps(str(dst_pdf))}, conf); err != nil {{
\t\tpanic(err)
\t}}
}}
'''
    with tempfile.NamedTemporaryFile("w", suffix=".go", delete=False, encoding="utf-8") as tf:
        tf.write(code)
        go_file = tf.name
    try:
        res = subprocess.run(["go", "run", go_file], cwd=str(repo_root), capture_output=True, text=True, timeout=60)
        return res.returncode == 0 and dst_pdf.exists()
    except Exception:
        return False
    finally:
        try:
            os.remove(go_file)
        except OSError:
            pass


def main() -> None:
    parser = argparse.ArgumentParser(description="Generate curated demo samples for mashu preview demo_mode")
    parser.add_argument("--out", default="demo-samples", help="Output directory (default: demo-samples)")
    parser.add_argument("--skip-encrypted-pdf", action="store_true", help="Skip Go pdfcpu encrypted PDF generation")
    args = parser.parse_args()

    repo_root = Path(__file__).resolve().parent.parent
    out_dir = Path(args.out).resolve()
    out_dir.mkdir(parents=True, exist_ok=True)

    pdf_path = out_dir / "product-brochure.pdf"
    pdf_path.write_bytes(make_minimal_two_page_pdf())

    make_xlsx(out_dir / "sales-report.xlsx")
    make_docx(out_dir / "mashu-intro.docx")
    make_dxf(out_dir / "bridge-plan.dxf")
    make_ofd(out_dir / "demo-invoice.ofd")
    make_archive(out_dir / "project-archive.zip")
    make_drawio(out_dir / "architecture.drawio")
    make_xmind(out_dir / "roadmap.xmind")
    make_markdown(out_dir / "demo-guide.md")

    has_enc_pdf = False
    if not args.skip_encrypted_pdf:
        has_enc_pdf = encrypt_pdf_with_go(repo_root, pdf_path, out_dir / "encrypted-contract.pdf", "mashu2026")

    manifest = [
        {
            "id": "pdf-brochure",
            "file": "product-brochure.pdf",
            "name": "mashu 产品白皮书.pdf",
            "title": "PDF 矢量文档（2 页）",
            "category": "PDF 与加密",
            "description": "体验目录/翻页、多行水印、图片流只读模式与 iframe 跳页联动",
            "badge": "推荐",
        },
        {
            "id": "xlsx-report",
            "file": "sales-report.xlsx",
            "name": "季度经营汇总.xlsx",
            "title": "Excel 多表工作簿",
            "category": "办公文档",
            "description": "支持合并单元格、冻结表头、表内搜索及网格 ↔ 原样 PDF 切换",
            "badge": "热推",
        },
        {
            "id": "docx-intro",
            "file": "mashu-intro.docx",
            "name": "mashu 服务说明.docx",
            "title": "Word 文档 (.docx)",
            "category": "办公文档",
            "description": "服务端 LibreOffice 高保真转换，支持矢量 PDF 与防泄密图片流",
        },
        {
            "id": "cad-bridge",
            "file": "bridge-plan.dxf",
            "name": "桥梁工程平面图.dxf",
            "title": "CAD 工程图纸 (.dxf)",
            "category": "工程与版式",
            "description": "纯 Go 矢量解析 + Canvas 60fps 缩放平移与图层独立开关",
            "badge": "纯 Go",
        },
        {
            "id": "ofd-invoice",
            "file": "demo-invoice.ofd",
            "name": "电子单据演示.ofd",
            "title": "国标版式文档 (.ofd)",
            "category": "工程与版式",
            "description": "GB/T 33190 版式纯 Go 矢量解析与 SVG 渲染",
        },
        {
            "id": "zip-archive",
            "file": "project-archive.zip",
            "name": "项目资料包.zip",
            "title": "多级中文压缩包 (.zip)",
            "category": "压缩包与图表",
            "description": "安全防 Zip Slip 解析目录树，包内 Markdown/CSV/代码在线钻取",
        },
        {
            "id": "drawio-arch",
            "file": "architecture.drawio",
            "name": "系统架构流程图.drawio",
            "title": "Draw.io 流程图",
            "category": "压缩包与图表",
            "description": "无外部依赖纯 Go 解析与交互式矢量 SVG 缩放拖拽",
        },
        {
            "id": "xmind-roadmap",
            "file": "roadmap.xmind",
            "name": "能力全景导图.xmind",
            "title": "XMind 思维导图",
            "category": "压缩包与图表",
            "description": "支持节点折叠展开、画布缩放与大纲视图切换",
        },
        {
            "id": "md-guide",
            "file": "demo-guide.md",
            "name": "快速体验指南.md",
            "title": "Markdown 与代码文档",
            "category": "文本与代码",
            "description": "支持渲染/源码一键切换、语法高亮与关键词搜索跳转",
        },
    ]
    if has_enc_pdf:
        manifest.insert(1, {
            "id": "pdf-encrypted",
            "file": "encrypted-contract.pdf",
            "name": "加密合同演示.pdf",
            "title": "加密 PDF（交互式输密）",
            "category": "PDF 与加密",
            "description": "未传密码直接弹出输密卡片，密码仅在内存单次解密不落盘",
            "badge": "新能力",
            "password_hint": "mashu2026",
        })

    (out_dir / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"Generated {len(manifest)} demo samples in {out_dir} (encrypted PDF: {'yes' if has_enc_pdf else 'skipped'})")


if __name__ == "__main__":
    main()
