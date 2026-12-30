package diagram

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "diagram-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func makeZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestXMindZENAndLegacyXMLAndSecurity(t *testing.T) {
	ctx := context.Background()

	zenJSON := `[
		{"id":"s1","title":"项目规划","rootTopic":{
			"id":"r1","title":"2026 产品路线图",
			"notes":{"plain":{"content":"核心目标备注"}},
			"labels":["Q4","重点"],
			"href":"https://example.com/roadmap",
			"children":{
				"attached":[
					{"id":"t1","title":"文件预览","href":"javascript:alert(1)","children":{"attached":[{"id":"t1a","title":"OFD 与邮件"}]}}
				],
				"detached":[{"id":"d1","title":"待定议题"}]
			}
		}},
		{"id":"s2","title":"风险清单","rootTopic":{"id":"r2","title":"安全防护"}}
	]`
	zenBytes := makeZip(t, map[string][]byte{"content.json": []byte(zenJSON)})
	var out bytes.Buffer
	if _, err := RenderXMind(ctx, tempBytesFile(t, zenBytes), &out, 4<<20); err != nil {
		t.Fatalf("RenderXMind ZEN failed: %v", err)
	}
	var doc mindmapDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sheets) != 2 || doc.Sheets[0].Root.Title != "2026 产品路线图" ||
		doc.Sheets[0].Root.Notes != "核心目标备注" || len(doc.Sheets[0].Root.Children) != 2 ||
		!doc.Sheets[0].Root.Children[1].Detached || doc.Sheets[0].Root.Children[0].Href != "" {
		t.Fatalf("unexpected XMind ZEN doc: %+v", doc)
	}

	legacyXML := `<?xml version="1.0" encoding="UTF-8"?>
<xmap-content xmlns="urn:xmind:xmap:xmlns:content:2.0">
  <sheet id="s1"><title>旧版画布</title>
    <topic id="r1"><title>中心主题</title>
      <notes><plain>旧版备注</plain></notes>
      <labels><label>标签A</label></labels>
      <children><topics type="attached"><topic id="c1"><title>分支主题</title></topic></topics></children>
    </topic>
  </sheet>
</xmap-content>`
	legacyBytes := makeZip(t, map[string][]byte{"content.xml": []byte(legacyXML)})
	out.Reset()
	if _, err := RenderXMind(ctx, tempBytesFile(t, legacyBytes), &out, 4<<20); err != nil {
		t.Fatalf("RenderXMind Legacy failed: %v", err)
	}
	doc = mindmapDocument{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Sheets) != 1 || doc.Sheets[0].Root.Notes != "旧版备注" {
		t.Fatalf("unexpected XMind Legacy doc: %+v (%v)", doc, err)
	}

	xxeXMind := makeZip(t, map[string][]byte{"content.xml": []byte(`<!DOCTYPE x [<!ENTITY a "b">]><xmap-content/>`)})
	if _, err := RenderXMind(ctx, tempBytesFile(t, xxeXMind), &bytes.Buffer{}, 4<<20); err == nil {
		t.Fatal("XXE XMind accepted")
	}
	if _, err := RenderXMind(ctx, tempBytesFile(t, makeZip(t, map[string][]byte{"a.txt": []byte("hi")})), &bytes.Buffer{}, 4<<20); err == nil {
		t.Fatal("non-XMind zip accepted")
	}
}

func TestDrawioAndBPMNAndSecurity(t *testing.T) {
	ctx := context.Background()

	page2Model := `<mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/><mxCell id="2" value="压缩页节点" style="ellipse;fillColor=#dae8fc;strokeColor=#6c8ebf;" vertex="1" parent="1"><mxGeometry x="40" y="40" width="120" height="60" as="geometry"/></mxCell></root></mxGraphModel>`
	var comp bytes.Buffer
	fw, _ := flate.NewWriter(&comp, flate.DefaultCompression)
	_, _ = fw.Write([]byte(url.QueryEscape(page2Model)))
	_ = fw.Close()
	page2B64 := base64.StdEncoding.EncodeToString(comp.Bytes())

	drawioXML := `<mxfile>
  <diagram id="d1" name="架构图">
    <mxGraphModel><root>
      <mxCell id="0"/><mxCell id="1" parent="0"/>
      <mxCell id="lane" value="业务层" style="swimlane;fillColor=#f5f5f5;strokeColor=#666666;" vertex="1" parent="1">
        <mxGeometry x="20" y="20" width="320" height="160" as="geometry"/>
      </mxCell>
      <object id="n1" label="&lt;b&gt;入口服务&lt;/b&gt;&lt;br/&gt;HTTP API">
        <mxCell style="rounded=1;fillColor=#d5e8d4;strokeColor=#82b366;" vertex="1" parent="lane">
          <mxGeometry x="20" y="50" width="110" height="50" as="geometry"/>
        </mxCell>
      </object>
      <mxCell id="n2" value="数据库" style="shape=cylinder3;fillColor=#fff2cc;strokeColor=#d6b656;" vertex="1" parent="lane">
        <mxGeometry x="180" y="45" width="90" height="60" as="geometry"/>
      </mxCell>
      <mxCell id="e1" value="读写" style="edgeStyle=orthogonalEdgeStyle;" edge="1" parent="1" source="n1" target="n2">
        <mxGeometry relative="1" as="geometry"/>
      </mxCell>
    </root></mxGraphModel>
  </diagram>
  <diagram id="d2" name="压缩页面">` + page2B64 + `</diagram>
</mxfile>`

	var out bytes.Buffer
	if _, err := RenderDiagram(ctx, tempBytesFile(t, []byte(drawioXML)), "drawio", &out, 4<<20); err != nil {
		t.Fatalf("RenderDiagram drawio failed: %v", err)
	}
	var doc diagramDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.DiagramType != "drawio" || len(doc.Pages) != 2 || len(doc.Pages[0].Nodes) != 3 || len(doc.Pages[0].Edges) != 1 || len(doc.Pages[1].Nodes) != 1 {
		t.Fatalf("unexpected drawio doc: %+v", doc)
	}
	var foundN1 *diagramNode
	for i := range doc.Pages[0].Nodes {
		if doc.Pages[0].Nodes[i].ID == "n1" {
			foundN1 = &doc.Pages[0].Nodes[i]
		}
	}
	if foundN1 == nil || foundN1.X != 40 || !strings.Contains(foundN1.Label, "入口服务") {
		t.Fatalf("n1 relative pos/label mismatch: %+v", foundN1)
	}

	bpmnXML := `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL"
  xmlns:bpmndi="http://www.omg.org/spec/BPMN/20100524/DI"
  xmlns:dc="http://www.omg.org/spec/DD/20100524/DC"
  xmlns:di="http://www.omg.org/spec/DD/20100524/DI">
  <bpmn:process id="p1" isExecutable="false">
    <bpmn:startEvent id="s1" name="提交申请"/>
    <bpmn:userTask id="t1" name="主管审批"/>
    <bpmn:exclusiveGateway id="g1" name="是否通过"/>
    <bpmn:endEvent id="e1" name="结束"/>
    <bpmn:sequenceFlow id="f1" sourceRef="s1" targetRef="t1"/>
    <bpmn:sequenceFlow id="f2" sourceRef="t1" targetRef="g1"/>
    <bpmn:sequenceFlow id="f3" name="通过" sourceRef="g1" targetRef="e1"/>
  </bpmn:process>
  <bpmndi:BPMNDiagram id="diag1" name="报销审批">
    <bpmndi:BPMNPlane bpmnElement="p1">
      <bpmndi:BPMNShape bpmnElement="s1"><dc:Bounds x="50" y="80" width="36" height="36"/></bpmndi:BPMNShape>
      <bpmndi:BPMNShape bpmnElement="t1"><dc:Bounds x="140" y="60" width="110" height="76"/></bpmndi:BPMNShape>
      <bpmndi:BPMNShape bpmnElement="g1"><dc:Bounds x="300" y="73" width="50" height="50"/></bpmndi:BPMNShape>
      <bpmndi:BPMNShape bpmnElement="e1"><dc:Bounds x="420" y="80" width="36" height="36"/></bpmndi:BPMNShape>
      <bpmndi:BPMNEdge bpmnElement="f1"><di:waypoint x="86" y="98"/><di:waypoint x="140" y="98"/></bpmndi:BPMNEdge>
      <bpmndi:BPMNEdge bpmnElement="f2"><di:waypoint x="250" y="98"/><di:waypoint x="300" y="98"/></bpmndi:BPMNEdge>
      <bpmndi:BPMNEdge bpmnElement="f3"><di:waypoint x="350" y="98"/><di:waypoint x="420" y="98"/></bpmndi:BPMNEdge>
    </bpmndi:BPMNPlane>
  </bpmndi:BPMNDiagram>
</bpmn:definitions>`
	out.Reset()
	if _, err := RenderDiagram(ctx, tempBytesFile(t, []byte(bpmnXML)), "bpmn", &out, 4<<20); err != nil {
		t.Fatalf("RenderDiagram bpmn failed: %v", err)
	}
	doc = diagramDocument{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.DiagramType != "bpmn" || len(doc.Pages) != 1 || len(doc.Pages[0].Nodes) != 4 || len(doc.Pages[0].Edges) != 3 {
		t.Fatalf("unexpected bpmn doc: %+v (%v)", doc, err)
	}

	bpmnNoDI := `<definitions><process id="p1"><startEvent id="s1" name="开始"/><serviceTask id="t1" name="自动校验"/><endEvent id="e1" name="完成"/><sequenceFlow id="f1" sourceRef="s1" targetRef="t1"/><sequenceFlow id="f2" sourceRef="t1" targetRef="e1"/></process></definitions>`
	out.Reset()
	if _, err := RenderDiagram(ctx, tempBytesFile(t, []byte(bpmnNoDI)), "bpmn", &out, 4<<20); err != nil {
		t.Fatalf("RenderDiagram bpmn auto-layout failed: %v", err)
	}
	doc = diagramDocument{}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Pages[0].Nodes) != 3 || len(doc.Pages[0].Edges) != 2 {
		t.Fatalf("unexpected auto-layout bpmn: %+v (%v)", doc, err)
	}

	xxe := []byte(`<!DOCTYPE mx [<!ENTITY x SYSTEM "file:///etc/passwd">]><mxfile/>`)
	if _, err := RenderDiagram(ctx, tempBytesFile(t, xxe), "drawio", &bytes.Buffer{}, 4<<20); err == nil {
		t.Fatal("XXE drawio accepted")
	}
	if _, err := RenderDiagram(ctx, tempBytesFile(t, []byte(`<mxfile/>`)), "bpmn", &bytes.Buffer{}, 4<<20); err == nil {
		t.Fatal("mxfile accepted as bpmn")
	}
}
