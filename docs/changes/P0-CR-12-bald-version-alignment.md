# A5 变更单 P0-CR-12：对齐 bald CLI 与框架模块

状态：已接受（2026-12-15；按用户授权的实现细节裁决），后由 P0-CR-13 替代。
级别：L2。

## 冲突

仓库 Go module 固定 bald/pkg v0.18.0，生成器 pin 却是 bald CLI v0.18.1。CLI v0.18.1 输出 internal/bootstrap 对 pkg/appkit/api 的依赖，但已锁定的 bald/pkg v0.18.0 不包含该包；当前环境无法从模块代理获取 bald/pkg v0.18.1。

## 决议

生成器和框架模块统一使用已锁定、可复现的 v0.18.0。通过 v0.18.0 CLI 重新生成 owned 文件，不手改生成物。升级两者时再作为一个配套版本变更验证。

## 影响与验证

- tools/bald-cli-version 设为 v0.18.0，AppSpec owned 文件以同版本生成。
- Makefile 的 bald-gen-check 使用该 pin，可由 BALD 覆盖。
- 验证生成漂移、服务 build、完整 Go gates 与 bald convention。
