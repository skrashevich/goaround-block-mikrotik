# goaround-block-mikrotik

[![Download nightly](https://img.shields.io/badge/dawnl.ink-download%20builds-blue)](https://dawnl.ink/skrashevich/goaround-block-mikrotik/workflows/ci/main)

RouterOS Route Management Tool.

This tool allows for management of routing entries in MikroTik RouterOS based on domain name resolutions. It supports listing existing routes, adding new routes, and updating or removing existing routes, making it suitable for dynamic DNS or IP address management tasks.

## Features

- **List Routes**: List existing routes filtered by a specified gateway and domain (as a comment).
- **Update Routes**: Automatically re-resolve domain names and update routing entries accordingly.
- **Add Routes**: Add new routes for resolved IP addresses with domain names as comments.
- **DNS validation**: Combines IPv4 answers from the system and public resolvers, ignoring unspecified, loopback, link-local, multicast, and broadcast addresses. If no usable IPv4 addresses remain, the command fails without changing existing routes. IPv6 routes are not supported.
- **Dry Run**: Simulate management actions without making changes to the RouterOS configuration.
- **Web UI**. Search routes, preview DNS results, apply route changes, remove individual routes or domains, and manage connection settings.

## Requirements

- Go programming environment
- RouterOS API library for Go (`github.com/go-routeros/routeros/v3`)

## Installation

1. Ensure Go is installed on your system.
2. Install with Go way:

   ```
   go install github.com/skrashevich/goaround-block-mikrotik@latest
   ```

__Nightly builds:__

   https://dawnl.ink/skrashevich/goaround-block-mikrotik/workflows/ci/main

## Usage

The tool can be run from the command line with various flags to control its operation:

```
./goaround-block-mikrotik -address <RouterOS IP>:<port> -username <username> -password <password> [options]
```

### Local web UI

```sh
goaround-block-mikrotik -web
```

Open [http://127.0.0.1:8765/](http://127.0.0.1:8765/) on the machine running the utility. Set another port with `-web-port`, or use `-web-port 0` to select a free port and print its URL.

The web UI uses the CLI's saved connection settings and system keyring. Open **Настройки** to set the MikroTik address, API user, and password. The connection check loads the router's interfaces into the gateway dropdown. Choose the manual entry option for an IP next hop. The route table shows static IPv4 `/32` entries in the main routing table with a domain as their comment and the configured gateway. Search covers the whole table, and each page can show 25, 50, or 100 domains. DNS preview shows the addresses before applying changes to a domain.

### Command Line Options

- `-domain <domain>`: Specify the domain to resolve and manage routes for.
- `-address <address>`: Set the RouterOS device's address with port (`IP:Port` format; default port is 8728 if unspecified).
- `-username <username>`: Username for RouterOS authentication (default is "admin").
- `-password <password>`: Password for RouterOS authentication.
- `-gateway <gateway>`: Specify the gateway IP address for the new routes.
- `-list`: Enable listing of routes that match the specified domain and gateway.
- `-update`: Update existing routes by re-resolving domain names.
- `-dry`: Simulate actions without applying changes to RouterOS.
- `-web` starts the local web UI.
- `-web-port <port>` sets the local web UI port (default `8765`).
- `-v`, `-version`: Print the current application version and exit.

### Examples

**Add blocked domain to routes
```
$ ./goaround-block-mikrotik -address 192.168.88.1 -username admin -password yourpassword -gateway l2tp-out1 -domain instagram.com

/ip/route/add =dst-address=31.13.72.174/32 =gateway=l2tp-out1 =comment=instagram.com

Routes updated successfully.
```

**List Current Routes**:

```
$ ./goaround-block-mikrotik -address 192.168.88.1 -username admin -password yourpassword -gateway l2tp-out1 -list | grep instagram

Route ID: *80000B82, Dst Address: 31.13.72.174/32, Gateway: l2tp-out1, Comment: instagram.com
```

**Update All Routes**:

```
./goaround-block-mikrotik -address 192.168.88.1 -username admin -password yourpassword -gateway l2tp-out1 -update
```

**Dry Run of Update**:

```
./goaround-block-mikrotik -address 192.168.88.1 -username admin -password yourpassword -gateway l2tp-out1 -update -dry
```

## Contributing

Contributions to improve the tool or extend its capabilities are welcome. Please submit pull requests or report issues through the project's GitHub page.

## License

This project is licensed under the MIT License. See the LICENSE file for more details.
