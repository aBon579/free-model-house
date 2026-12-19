package credit

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// 客户端签名向量（由 Python 按客户端打包产物里的公式算出）。
//
// ⚠️ **这组向量必须逐字节对上** ——
//
//	`yy` 与 `x-signature` 都是对**字节**算的摘要；
//	公式里任何一处差异（少了盐、query 顺序不同、编码方式不同）
//	都会算出另一个值，而症状是"上游回假成功但不记账"，
//	排查起来极难。所以把客户端的算法钉成测试向量。
type minimaxVector struct {
	SignedPath string `json:"signedPath"`
	YYBody     string `json:"yyBody"`
	BodyText   string `json:"bodyText"`
	NowMs      int64  `json:"nowMs"`
	YY         string `json:"yy"`
	XSignature string `json:"xSignature"`
	XTimestamp string `json:"xTimestamp"`
}

const minimaxVectorFile = "testdata/minimax_signature_vectors.json"

func TestMinimaxSignatureMatchesClientVectors(t *testing.T) {
	raw, err := os.ReadFile(minimaxVectorFile)
	if err != nil {
		t.Fatalf("读向量文件失败: %v", err)
	}
	var vectors []minimaxVector
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("解向量文件失败: %v", err)
	}
	if len(vectors) == 0 {
		t.Fatalf("向量文件是空的")
	}
	for _, v := range vectors {
		now := time.UnixMilli(v.NowMs)
		if got := minimaxYYHex(v.SignedPath, v.YYBody, now); got != v.YY {
			t.Fatalf("yy 头与客户端不一致:\n got %s\nwant %s\n path %s", got, v.YY, v.SignedPath)
		}
		if got := minimaxSignHex(v.XTimestamp, v.BodyText); got != v.XSignature {
			t.Fatalf("x-signature 与客户端不一致:\n got %s\nwant %s", got, v.XSignature)
		}
	}
}
