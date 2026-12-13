//go:build ignore

// 同步两个单文件安装器共用的升级流程，无需在目标主机加载外部脚本。
package main

import (
	"bytes"
	"log"
	"os"
)

func split(name string) (before, block, after []byte) {
	data, err := os.ReadFile(name)
	if err != nil {
		log.Fatal(err)
	}
	const start = "# --- BEGIN shared upgrade ---"
	const end = "# --- END shared upgrade ---"
	left, right := bytes.Index(data, []byte(start)), bytes.Index(data, []byte(end))
	if left < 0 || right <= left {
		log.Fatalf("%s 缺少升级逻辑标记", name)
	}
	right += len(end)
	return data[:left], data[left:right], data[right:]
}

func main() {
	const target = "install-agent.sh"
	_, source, _ := split("install-master.sh")
	before, current, after := split(target)
	if !bytes.Equal(source, current) {
		if err := os.WriteFile(target, bytes.Join([][]byte{before, source, after}, nil), 0755); err != nil {
			log.Fatal(err)
		}
	}
}
