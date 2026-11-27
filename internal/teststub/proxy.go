package teststub

import (
	"fmt"
	"net"
	"os"
)

// RunWithRejectingProxy 把标准库对非回环地址的代理请求送到本地，收到连接即关闭。
func RunWithRejectingProxy(run func() int) int {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "测试用的假代理监听失败:", err)
		return 1
	}
	defer listener.Close()
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Setenv(name, "http://"+listener.Addr().String())
	}
	for _, name := range []string{"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy"} {
		os.Setenv(name, "")
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	return run()
}
