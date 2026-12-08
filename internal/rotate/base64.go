package rotate

import "encoding/base64"

// encodeBase64 编码为标准 base64（供远端 shell 解码回原内容）。
func encodeBase64(s string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(s)), nil
}
