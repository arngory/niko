package libcore

var intfBox BoxPlatformInterface
var intfNiko NikoInterface

var useProcfs bool
var isBgProcess bool

type NikoInterface interface {
	UseOfficialAssets() bool
	// RootStore is the setting of the roots chains are verified against: chrome, mozilla or system (certs.go)
	RootStore() string
	Selector_OnProxySelected(selectorTag string, tag string)
	// the running core's connections through the node's outbound do not open: [count] of them in a short while, to
	// more than one place (dialfail.go); the watchdog checks the profile at once
	ConnectionsFailing(count int32)
	// AttestSign signs message (base64url) with the app-attest key of the node nodeID (32 hex digits), SHA256withECDSA
	// (app-attest-client.md §4.2): "<key_id>.<signature DER>", both base64url; "" when there is no key or it fails.
	// previous: with the key before that one, where it is still kept: a relay has just not known the last one
	AttestSign(nodeID string, message string, previous bool) string
	// AttestRefused: the node refused a flow of the outbound with Niko-Refused attest or attest-required (§6)
	AttestRefused(outbound string, refused string, udp bool)
	// AttestRegister: the exit does not know the key, or its verdict no longer fits (status 0x01, 0x03): register again
	AttestRegister(nodeID string)
}

type BoxPlatformInterface interface {
	StartDefaultInterfaceMonitor(id int64, listener InterfaceUpdateListener) error
	CloseDefaultInterfaceMonitor(id int64) error
	AutoDetectInterfaceControl(fd int32) error
	OpenTun(singTunOptionsJson, tunPlatformOptionsJson string) (int, error)
	UseProcFS() bool
	FindConnectionOwner(ipProtocol int32, sourceAddress string, sourcePort int32, destinationAddress string, destinationPort int32) (int32, error)
	PackageNameByUid(uid int32) (string, error)
	UIDByPackageName(packageName string) (int32, error)
	WIFIState() string
}
