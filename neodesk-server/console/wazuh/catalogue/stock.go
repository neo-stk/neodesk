package catalogue

import (
	"encoding/json"
	"fmt"
	"strings"
)

// windowsEvent is a Windows event as the Wazuh agent sends it from an
// event channel: the event's XML in the member Event of a JSON object, on
// the queue "f" of the location EventChannel. The manager's own decoder
// (windows_eventchannel) reads it; logtest can't.
func windowsEvent(provider string, id int, channel, keywords string, level int, data [][2]string) StockEvent {
	var d strings.Builder
	for _, kv := range data {
		fmt.Fprintf(&d, "<Data Name='%s'>%s</Data>", kv[0], kv[1])
	}
	x := fmt.Sprintf("<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='%s'/>"+
		"<EventID>%d</EventID><Version>0</Version><Level>%d</Level><Task>0</Task><Opcode>0</Opcode><Keywords>%s</Keywords>"+
		"<TimeCreated SystemTime='2026-12-05T10:15:00.0000000Z'/><EventRecordID>1</EventRecordID><Correlation/>"+
		"<Execution ProcessID='4' ThreadID='8'/><Channel>%s</Channel><Computer>pc-01</Computer><Security/></System>"+
		"<EventData>%s</EventData></Event>", provider, id, level, keywords, channel, d.String())
	b, err := json.Marshal(map[string]string{"Message": "NeoDesk content pack test event", "Event": x})
	if err != nil {
		panic(err)
	}
	return StockEvent{Queue: "f", Location: "EventChannel", Message: string(b)}
}

// windowsGroup is event 4732, a member added to a local group, or 4733, a
// member removed from one, by the group's SID. Wazuh's rule 60154 answers
// both.
func windowsGroup(id int, sid, group string) StockEvent {
	return windowsEvent("Microsoft-Windows-Security-Auditing", id, "Security", "0x8020000000000000", 0, [][2]string{
		{"MemberSid", "S-1-5-21-1-2-3-1001"}, {"TargetUserName", group}, {"TargetDomainName", "Builtin"},
		{"TargetSid", sid}, {"SubjectUserName", "vector-user"}})
}

// linuxLine is a line of a Linux authentication log as the agent reads it
// with log_format syslog, after an RFC 3164 header.
func linuxLine(program string) StockEvent {
	return StockEvent{Queue: "1", Location: "/var/log/auth.log", Message: "Dec  5 10:15:00 pc-01 " + program}
}

// defenderOff is Defender's event 5001: real-time protection switched
// off.
func defenderOff() StockEvent {
	return windowsEvent("Microsoft-Windows-Windows Defender", 5001, "Microsoft-Windows-Windows Defender/Operational", "0x8000000000000000", 4,
		[][2]string{{"Product Name", "Microsoft Defender Antivirus"}})
}

// firewallRuleAdded is the Windows firewall's event 2004: a rule added,
// which no endpoint rule looks at.
func firewallRuleAdded() StockEvent {
	return windowsEvent("Microsoft-Windows-Windows Firewall With Advanced Security", 2004,
		"Microsoft-Windows-Windows Firewall With Advanced Security/Firewall", "0x8000020000000000", 4,
		[][2]string{{"RuleId", "vector-rule"}, {"RuleName", "vector rule"}})
}
