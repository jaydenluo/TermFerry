package store

import (
	"encoding/json"
	"testing"
)

// TestEmptyListsSerializeAsArray 回归测试：空结果必须序列化成 [] 而不是 null。
//
// 背景：Go 的 nil slice 序列化成 JSON null，前端拿到 null 后
// 执行 keys.length / logs.map 会在渲染期抛异常，React 随即卸载整棵组件树，
// 表现为「窗口还在但界面全白」。这里锁定空列表的序列化行为。
func TestEmptyListsSerializeAsArray(t *testing.T) {
	db, err := Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	keys := NewKeyRepo(db)
	servers := NewServerRepo(db)
	bindings := NewBindingRepo(db)
	audit := NewAuditRepo(db)
	logs := NewLogRepo(db)

	keyList, err := keys.List()
	if err != nil {
		t.Fatalf("ListKeys 失败: %v", err)
	}
	serverList, err := servers.List()
	if err != nil {
		t.Fatalf("ListServers 失败: %v", err)
	}
	bindList, err := bindings.ListByServer("nonexistent")
	if err != nil {
		t.Fatalf("ListByServer 失败: %v", err)
	}
	bindByKey, err := bindings.ListByKey("nonexistent")
	if err != nil {
		t.Fatalf("ListByKey 失败: %v", err)
	}
	auditList, err := audit.List(10)
	if err != nil {
		t.Fatalf("AuditRepo.List 失败: %v", err)
	}
	logList, err := logs.Recent(10)
	if err != nil {
		t.Fatalf("LogRepo.Recent 失败: %v", err)
	}

	cases := []struct {
		name string
		got  any
	}{
		{"ListKeys", keyList},
		{"ListServers", serverList},
		{"ListByServer", bindList},
		{"ListByKey", bindByKey},
		{"AuditList", auditList},
		{"LogRecent", logList},
	}

	for _, c := range cases {
		b, err := json.Marshal(c.got)
		if err != nil {
			t.Fatalf("%s 序列化失败: %v", c.name, err)
		}
		if string(b) != "[]" {
			t.Errorf("%s 空结果应序列化为 []，实际是 %s", c.name, string(b))
		}
	}
}
