package onebot

// StubBackend 是"微信接入层未接通"时的占位实现。
//
// 设计原则（不许伪造）：
//   - 任何需要微信数据的能力一律返回 errNotLogin（→ 1403），而不是编造数据
//   - Status().Good=false，让 /health 与 get_status 如实反映"未就绪"
//   - 协议层可以先用它联调（NoneBot2 能连上、能收到 1403，属于预期行为）
type StubBackend struct{}

func NewStubBackend() *StubBackend { return &StubBackend{} }

func (s *StubBackend) Login() (LoginInfo, error) { return LoginInfo{}, errNotLogin }
func (s *StubBackend) Status() Status {
	return Status{Online: false, Good: false, Backend: "stub", Reason: "wechat backend not connected (M0/M2 pending)"}
}
func (s *StubBackend) SendPrivate(int64, []Segment) (int64, error) { return 0, errNotLogin }
func (s *StubBackend) SendGroup(int64, []Segment) (int64, error)   { return 0, errNotLogin }
func (s *StubBackend) DeleteMsg(int64) error                        { return errNotLogin }
func (s *StubBackend) GetMsg(int64) (map[string]any, error)        { return nil, errNotLogin }
func (s *StubBackend) GetGroupMsgHistory(int64, int, int64) ([]map[string]any, error) {
	return nil, errNotLogin
}
func (s *StubBackend) GetFriendMsgHistory(int64, int, int64) ([]map[string]any, error) {
	return nil, errNotLogin
}
func (s *StubBackend) FriendList() ([]map[string]any, error) { return nil, errNotLogin }
func (s *StubBackend) GroupList() ([]map[string]any, error)  { return nil, errNotLogin }
func (s *StubBackend) GroupMemberList(int64) ([]map[string]any, error) {
	return nil, errNotLogin
}
func (s *StubBackend) GroupMemberInfo(int64, int64) (map[string]any, error) {
	return nil, errNotLogin
}
func (s *StubBackend) GroupInfo(int64) (map[string]any, error)    { return nil, errNotLogin }
func (s *StubBackend) StrangerInfo(int64) (map[string]any, error) { return nil, errNotLogin }
func (s *StubBackend) SetGroupKick(int64, int64, bool) error      { return errNotLogin }
func (s *StubBackend) SetGroupAdmin(int64, int64, bool) error     { return errNotLogin }
func (s *StubBackend) SetGroupCard(int64, int64, string) error    { return errNotLogin }
func (s *StubBackend) SetGroupLeave(int64, bool) error            { return errNotLogin }
func (s *StubBackend) SetFriendAddRequest(string, bool, string) error {
	return errNotLogin
}
func (s *StubBackend) SetGroupAddRequest(string, string, bool, string) error {
	return errNotLogin
}
func (s *StubBackend) GetForwardMsg(string) ([]map[string]any, error) { return nil, errNotLogin }
func (s *StubBackend) GetImage(string) (map[string]any, error)        { return nil, errNotLogin }
func (s *StubBackend) GetRecord(string, string) (map[string]any, error) {
	return nil, errNotLogin
}
func (s *StubBackend) GetCredentials() (map[string]any, error) { return nil, errNotLogin }
func (s *StubBackend) CanSendImage() bool                      { return false }
func (s *StubBackend) CanSendRecord() bool                     { return false }
