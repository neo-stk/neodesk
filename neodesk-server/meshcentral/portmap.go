package meshcentral

import "fmt"

// TunnelOpts optional MeshCentral tunnel fields (TCP/UDP relay targets).
type TunnelOpts struct {
	TCPAddr string
	TCPPort int
	UDPAddr string
	UDPPort int
	// Guest says that somebody with a guest link opens the tunnel, no account.
	Guest bool
	// ask is the question before it, set by createRelayTunnel.
	ask question
}

// relayTarget checks where a port relay goes: 127.0.0.1 without a host.
func relayTarget(host string, port int) (string, error) {
	if port <= 0 || port > 65535 {
		return "", fmt.Errorf("invalid target port")
	}
	if host == "" {
		return "127.0.0.1", nil
	}
	return host, nil
}

// CreateTcpRelayTunnel opens a TCP port relay through the MeshAgent (MeshCentral p=14).
func (g *Gateway) CreateTcpRelayTunnel(peerID, userID, relayBase, targetHost string, targetPort int) (string, string, error) {
	targetHost, err := relayTarget(targetHost, targetPort)
	if err != nil {
		return "", "", err
	}
	opts := &TunnelOpts{TCPAddr: targetHost, TCPPort: targetPort}
	return g.createRelayTunnel(peerID, userID, relayBase, relayProtocolTCP, "tcp_relay", false, false, opts)
}

// CreateUdpRelayTunnel opens a UDP port relay through the MeshAgent.
func (g *Gateway) CreateUdpRelayTunnel(peerID, userID, relayBase, targetHost string, targetPort int) (string, string, error) {
	targetHost, err := relayTarget(targetHost, targetPort)
	if err != nil {
		return "", "", err
	}
	opts := &TunnelOpts{UDPAddr: targetHost, UDPPort: targetPort}
	return g.createRelayTunnel(peerID, userID, relayBase, relayProtocolTCP, "udp_relay", false, false, opts)
}
