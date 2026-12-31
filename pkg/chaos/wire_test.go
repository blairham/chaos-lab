// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
)

var updateWire = flag.Bool("update-wire", false, "rewrite testdata/shared-wire.golden from chaos.proto")

const wireGolden = "testdata/shared-wire.golden"

const wireHeader = `// The shared wire of chaos.proto, pinned by TestSharedWireOnlyGrows.
// Programs that carry an older copy of chaos.proto decode these entries:
// never renumber, retype or remove one. Add with -update-wire; never edit
// an existing line by hand. Names after '#' are not compared.
`

// notShared are the parts of chaos.proto that programs carrying an older copy
// of it, as a subset, never had. Everything else is the shared wire, which
// those programs decode: it may only grow. ContainerUsage and
// PodList.statuses came later; the Environment service and its messages were
// chaos-lab's own until v0.14.0. The generic faults (InjectFault, RevertFault
// and their messages), ChaosMeshReq's component fields and
// TargetInfo.unavailable were added after the wire was frozen.
var notShared = map[protoreflect.FullName]bool{
	"chaoslab.ChaosMeshReq.component":        true,
	"chaoslab.ChaosMeshReq.target_component": true,
	"chaoslab.FaultReq":                      true,
	"chaoslab.FaultHandle":                   true,
	"chaoslab.Target.InjectFault":            true,
	"chaoslab.Target.RevertFault":            true,
	"chaoslab.TargetInfo.unavailable":        true,
	"chaoslab.TargetInfo.UnavailableEntry":   true,
	"chaoslab.ContainerUsageReq":             true,
	"chaoslab.ContainerUsage":                true,
	"chaoslab.ContainerUsageReply":           true,
	"chaoslab.PodStatus":                     true,
	"chaoslab.PodList.statuses":              true,
	"chaoslab.Target.ContainerUsage":         true,
	"chaoslab.Environment":                   true,
	"chaoslab.ProviderInfo":                  true,
	"chaoslab.ProvisionRequest":              true,
	"chaoslab.AttachRequest":                 true,
	"chaoslab.TeardownRequest":               true,
	"chaoslab.ProvisionEvent":                true,
	"chaoslab.EnvironmentDescriptor":         true,
	"chaoslab.ComponentRef":                  true,
}

// TestSharedWireOnlyGrows pins the shared wire: for every message, field,
// enum value and rpc in it, the number, kind, cardinality and type. A change
// that renumbers, retypes or removes any of them breaks a program decoding
// an older copy of chaos.proto, and fails here. Adding is free: an entry the
// golden file does not list is ignored until -update-wire records it.
//
// Names are recorded after a '#' and not compared, since the wire never
// carries them. The one rename so far: RigSpec became Stack in v0.14.0.
func TestSharedWireOnlyGrows(t *testing.T) {
	have := sharedWire(File_chaos_proto)
	if *updateWire {
		if err := os.WriteFile(wireGolden, []byte(wireHeader+strings.Join(have, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	f, err := os.Open(wireGolden)
	if err != nil {
		t.Fatalf("%v (run go test -run TestSharedWireOnlyGrows -update-wire to write it)", err)
	}
	defer f.Close()

	current := map[string]string{}
	for _, line := range have {
		k, v := splitWire(line)
		current[k] = v
	}
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		n++
		k, want := splitWire(line)
		got, ok := current[k]
		switch {
		case !ok:
			t.Errorf("%s: gone from the shared wire (want %s)", k, want)
		case got != want:
			t.Errorf("%s: is %s, was %s", k, got, want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("%s pins nothing", wireGolden)
	}
}

// splitWire splits a golden line into its key (what it is and its number)
// and what must not change about it, dropping the name after '#'.
func splitWire(line string) (key, value string) {
	if i := strings.Index(line, "#"); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return line, ""
	}
	return fields[0] + " " + fields[1], strings.Join(fields[2:], " ")
}

// sharedWire lists the shared wire of fd, one sorted line per entry:
//
//	field  chaoslab.Msg.<number>   <kind> <cardinality> [<message or enum>] # <name>
//	value  chaoslab.Enum.<number>  # <name>
//	rpc    chaoslab.Svc.<Method>   <in> [stream] -> <out> [stream]
func sharedWire(fd protoreflect.FileDescriptor) []string {
	var out []string
	var messages func(ms protoreflect.MessageDescriptors)
	messages = func(ms protoreflect.MessageDescriptors) {
		for i := range ms.Len() {
			m := ms.Get(i)
			if notShared[m.FullName()] {
				continue
			}
			fs := m.Fields()
			for j := range fs.Len() {
				fld := fs.Get(j)
				if notShared[fld.FullName()] {
					continue
				}
				typ := ""
				switch fld.Kind() {
				case protoreflect.MessageKind, protoreflect.GroupKind:
					typ = " " + string(fld.Message().FullName())
				case protoreflect.EnumKind:
					typ = " " + string(fld.Enum().FullName())
				}
				out = append(out, fmt.Sprintf("field %s.%d %s %s%s # %s",
					m.FullName(), fld.Number(), fld.Kind(), fld.Cardinality(), typ, fld.Name()))
			}
			messages(m.Messages())
		}
	}
	messages(fd.Messages())

	es := fd.Enums()
	for i := range es.Len() {
		e := es.Get(i)
		vs := e.Values()
		for j := range vs.Len() {
			v := vs.Get(j)
			out = append(out, fmt.Sprintf("value %s.%d # %s", e.FullName(), v.Number(), v.Name()))
		}
	}

	ss := fd.Services()
	for i := range ss.Len() {
		s := ss.Get(i)
		if notShared[s.FullName()] {
			continue
		}
		ms := s.Methods()
		for j := range ms.Len() {
			m := ms.Get(j)
			if notShared[m.FullName()] {
				continue
			}
			out = append(out, fmt.Sprintf("rpc %s %s%s -> %s%s", m.FullName(),
				m.Input().FullName(), stream(m.IsStreamingClient()),
				m.Output().FullName(), stream(m.IsStreamingServer())))
		}
	}
	slices.Sort(out)
	return out
}

func stream(on bool) string {
	if on {
		return " stream"
	}
	return ""
}
