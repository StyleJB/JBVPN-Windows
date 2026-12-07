# Third-party components

This repository contains or depends on third-party software. Their licenses
apply independently of the JB VPN source-available license.

- Go modules and Wails dependencies: see `src/go.mod`, `src/go.sum` and the
  upstream projects.
- Android: Jetpack Compose, Kotlin, OkHttp and other Gradle dependencies: see
  `JBVpnApp/app/build.gradle.kts` and the upstream projects.
- `JBVpnApp/app/libs/libxray.jar` — Xray/V2Ray ecosystem component. See the
  upstream Xray-core project and its license.
- `JBVpnApp/app/libs/libopenvpn3.jar` — OpenVPN 3 component. See the upstream
  OpenVPN 3 project and its license.
- Release assets may include third-party binaries (Xray, sing-box, Wintun,
  OpenVPN). Their upstream licenses apply.

If you believe a notice is missing or incorrect, contact support@jbvpn.ru.
