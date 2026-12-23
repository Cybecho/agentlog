package keywords

import (
	"reflect"
	"testing"
)

func TestInsights(t *testing.T) {
	var rs []Request
	labels := map[string]Label{}
	add := func(d int64, text string, lb Label) {
		r := req(base+d*day, text)
		rs = append(rs, r)
		labels[Candidates([]Request{r})[0].Key] = lb
	}
	old := Label{Area: "homelab", Kind: "fix", Mood: "calm", Topic: "Docker"}
	hot := Label{Area: "dev", Kind: "nonsense", Mood: "excited", Topic: "블로그"}
	for i, s := range []string{"도커 하나", "도커 둘째", "도커 셋째", "도커 넷째"} {
		add(int64(i), s, old)
	}
	for i, s := range []string{"블로그 하나", "블로그 둘째", "블로그 셋째"} {
		add(37+int64(i), s, hot)
	}
	add(20, "라우터 교체", Label{Area: "homelab", Kind: "infra"})
	rs = append(rs, req(base+39*day, "아직 읽지 않은 요청"))

	r := Analyze(rs, Options{FromTS: base, ToTS: base + 40*day, Location: kst, Labels: labels, Topics: map[string]string{"homelab/Docker": "컨테이너"}})
	if r.TaskRequests != 9 || r.Labelled != 8 {
		t.Fatalf("requests=%d labelled=%d", r.TaskRequests, r.Labelled)
	}
	got := map[string]Topic{}
	for _, x := range r.Topics {
		got[x.Key] = x
	}
	d := got["homelab/Docker"]
	if len(got) != 3 || r.Topics[0].Key != "homelab/Docker" || d.Count != 4 || d.Detail != "컨테이너" || d.AreaLabel != "서버·홈랩" || d.Rest {
		t.Fatalf("topics=%+v", r.Topics)
	}
	if len(d.Kinds) != 1 || d.Kinds[0].Key != "fix" || d.Kinds[0].Count != 4 {
		t.Fatalf("kinds=%+v", d.Kinds)
	}
	if !got["homelab/"].Rest || got["homelab/"].Count != 1 {
		t.Fatalf("ungrouped=%+v", got["homelab/"])
	}
	if !reflect.DeepEqual(r.Rising, []string{"dev/블로그"}) || !reflect.DeepEqual(r.Paused, []string{"homelab/Docker"}) {
		t.Fatalf("rising=%v paused=%v", r.Rising, r.Paused)
	}
	if r.Areas[0].Key != "homelab" || r.Areas[0].Count != 5 || r.Hours[10] != 9 {
		t.Fatalf("areas=%+v hours=%v", r.Areas, r.Hours)
	}
	n := 0
	for _, v := range d.Trend {
		n += v
	}
	if n != 4 || d.Trend[0] == 0 {
		t.Fatalf("trend=%v", d.Trend)
	}
	if w := word(r, "블로그"); w == nil || w.Area != "dev" {
		t.Fatalf("word area=%+v", w)
	}
}

func TestInsightsWithoutLabels(t *testing.T) {
	r := all(req(base, "도커 설치"), req(base+day, "블로그 작성"))
	if r.Labelled != 0 || r.Topics == nil || len(r.Topics) != 0 || r.Rising == nil || r.Paused == nil || r.Hours[10] != 2 {
		t.Fatalf("insights=%+v", r.Insights)
	}
}

func TestCandidates(t *testing.T) {
	kid := req(base, "하위 작업")
	kid.ParentRef = "p"
	got := Candidates([]Request{req(base, "같은 요청"), req(base+day, "같은 요청"), req(base+2*day, "다른 요청"), kid})
	if len(got) != 2 || got[0].Text != "다른 요청" || got[1].Key == got[0].Key {
		t.Fatalf("candidates=%+v", got)
	}
}
