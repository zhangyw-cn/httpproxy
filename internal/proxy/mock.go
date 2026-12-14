package proxy

import "github.com/zhangyw-cn/httpproxy/internal/mock"

// SetMock stores the program used for later requests. A nil program stores
// mock.Empty(). The program is not applied to an in-flight request.
func (p *Proxy) SetMock(prog *mock.Program) {
	if prog == nil {
		prog = mock.Empty()
	}
	p.mu.Lock()
	p.mockProg = prog
	p.mu.Unlock()
}

func (p *Proxy) mockProgram() *mock.Program {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mockProg
}
