package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadCatalog(t *testing.T) {
	tests := []struct {
		name           string
		json           string // written to apps.json; no file when empty
		dir            bool   // create apps.json as a directory to force a read fail
		want           []string
		licences, dois []string
		apptainerArgs  []string
		passEnv        []string
		entries        []string // "label:exec" per entry, checked when set
		description    string
		published      download
		arch           string // the host architecture, when set
		archFromNames  bool
		armWords       []string // arch_arm64, when set
		wantErr        string
	}{
		{name: "missing file", wantErr: "no catalog at "},
		{name: "path is a directory", dir: true, wantErr: "reading catalog: "},
		{name: "invalid JSON", json: "{", wantErr: "unexpected end of JSON input"},
		{name: "an empty catalog", json: "{}"},
		{name: "null", json: "null"},
		{name: "no entries", json: `{"fsl": {"apps": {}}}`},
		{name: "graphical entry shares the container",
			json: `{"fsl": {"categories": ["a", "b"], "apps": {
				"fsl 6.0.3": {"version": "20200905", "exec": ""},
				"fsleyesGUI-fsl 6.0.3": {"version": "20200905", "exec": "fsleyes"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_20200905 [a b] graphical"}},
		{name: "metadata is distinct and sorted",
			json: `{"fsl":{"apps":{
				"fsl 1":{"version":"1","license":["MIT","Apache-2.0"],"doi":"b"},
				"GUI-fsl 1":{"version":"1","license":["MIT","BSD"],"doi":"a"},
				"other-fsl 1":{"version":"1","doi":"b"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, licences: []string{"Apache-2.0", "BSD", "MIT"}, dois: []string{"a", "b"}},
		{name: "apptainer args", json: `{"fsl":{"apps":{
				"fsl 1":{"version":"1","apptainer_args":["--bind","/dev/fuse"]},
				"GUI-fsl 1":{"version":"1","apptainer_args":["--bind","/dev/fuse"]}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, apptainerArgs: []string{"--bind", "/dev/fuse"}},
		{name: "pass_env normalized and agreed as a set across entries", json: `{"whiterabbit":{"apps":{
				"whiterabbit 1.0.0":{"version":"20261220","pass_env":["WHITERABBIT_HEAP","WHITERABBIT_EXTRA_JDBC_DIR","WHITERABBIT_HEAP"]},
				"whiteRabbitGUI-whiterabbit 1.0.0":{"version":"20261220","exec":"whiteRabbit","pass_env":["WHITERABBIT_EXTRA_JDBC_DIR","WHITERABBIT_HEAP"]},
				"hidden-whiterabbit 1.0.0":{"version":"20261220","show_in_applist":false,"pass_env":["WHITERABBIT_HEAP","WHITERABBIT_EXTRA_JDBC_DIR"]}}}}`,
			want: []string{"whiterabbit/1.0.0 whiterabbit_1.0.0_20261220 [] graphical"}, passEnv: []string{"WHITERABBIT_EXTRA_JDBC_DIR", "WHITERABBIT_HEAP"},
			entries: []string{"whiteRabbit:whiteRabbit"}},
		{name: "pass_env disagrees with hidden or other-arch entry", arch: "amd64", json: `{"whiterabbit":{"apps":{
				"whiterabbit 1.0.0":{"version":"20261220","pass_env":["WHITERABBIT_HEAP"]},
				"arm-whiterabbit 1.0.0":{"version":"20261220","architecture":"aarch64","pass_env":["WHITERABBIT_EXTRA_JDBC_DIR"]}}}}`,
			wantErr: "with pass_env"},
		{name: "pass_env invalid env name", json: `{"usagi":{"apps":{"usagi 1.4.3":{"version":"1","pass_env":["1BAD"]}}}}`,
			wantErr: `has invalid pass_env "1BAD"`},
		{name: "pass_env control character", json: `{"usagi":{"apps":{"usagi 1.4.3":{"version":"1","pass_env":["USAGI\u001b[2J"]}}}}`,
			wantErr: "has a control character"},
		{name: "size and SHA-256", json: `{"fsl":{"apps":{
				"fsl 1":{"version":"1","size":42,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				"GUI-fsl 1":{"version":"1","size":42,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, published: download{size: 42, sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
		{name: "SHA-256 in capitals", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","sha256":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}}}`,
			wantErr: "not 64 lowercase hex digits"},
		{name: "short SHA-256", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","sha256":"abc"}}}}`,
			wantErr: "not 64 lowercase hex digits"},
		{name: "negative size", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","size":-1}}}}`,
			wantErr: "negative size"},
		{name: "SHA-256s that disagree", json: `{"fsl":{"apps":{
				"fsl 1":{"version":"1","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				"GUI-fsl 1":{"version":"1"}}}}`,
			wantErr: "different sizes or SHA-256s"},
		{name: "apptainer args that disagree", json: `{"fsl":{"apps":{
				"fsl 1":{"version":"1","apptainer_args":["--bind","/dev/fuse"]},
				"GUI-fsl 1":{"version":"1"}}}}`,
			wantErr: "with apptainer_args"},
		{name: "escape in a tool name", json: "{\"fsl\\u001b[2J\": {\"apps\": {\"fsl 1\": {\"version\": \"1\"}}}}",
			wantErr: "has a control character"},
		{name: "bidi override in an entry key", json: `{"fsl": {"apps": {"GUI\u202e-fsl 1": {"version": "1"}}}}`,
			wantErr: `catalog entry "GUI\u202e-fsl 1" of "fsl" has a control character`},
		{name: "newline in a version", json: `{"fsl": {"apps": {"fsl 1\n": {"version": "1"}}}}`,
			wantErr: "has a control character"},
		{name: "escape in a category", json: `{"fsl": {"categories": ["a\u001b]0;x\u0007"], "apps": {"fsl 1": {"version": "1"}}}}`,
			wantErr: "has a control character"},
		{name: "escape in a licence", json: `{"fsl": {"apps": {"fsl 1": {"version": "1", "license": ["\u001b[2J"]}}}}`,
			wantErr: "has a control character"},
		{name: "escape in a DOI", json: `{"fsl": {"apps": {"fsl 1": {"version": "1", "doi": "\u001b[31m10.1/x"}}}}`,
			wantErr: "has a control character"},
		{name: "escape in a build date", json: `{"fsl": {"apps": {"fsl 1": {"version": "\u001b[31m1"}}}}`,
			wantErr: "has a control character"},
		{name: "escape in exec", json: `{"fsl": {"apps": {"GUI-fsl 1": {"version": "1", "exec": "x\u001b[2J"}}}}`,
			wantErr: "has a control character"},
		{name: "slash in a tool", json: `{"a/b": {"apps": {"a/b 1": {"version": "1"}}}}`,
			wantErr: `with "/", ":" or ".."`},
		{name: "dots in a version", json: `{"fsl": {"apps": {"fsl ..": {"version": "1"}}}}`,
			wantErr: `with "/", ":" or ".."`},
		{name: "dot as a version", json: `{"fsl": {"apps": {"fsl .": {"version": "1"}}}}`,
			wantErr: `or that is "."`},
		{name: "colon in a version", json: `{"fsl": {"apps": {"fsl 1.0:bin": {"version": "1"}}}}`,
			wantErr: `with "/", ":" or ".."`},
		{name: "path as a build date", json: `{"fsl": {"apps": {"fsl 1": {"version": "../.."}}}}`,
			wantErr: `with "/", ":" or ".."`},
		{name: "empty apptainer args element", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":[""]}}}}`,
			wantErr: `apptainer_args element ""`},
		{name: "apptainer args: a word after an option without a value", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--nv","/other.sif"]}}}}`,
			wantErr: `apptainer_args element "/other.sif"`},
		{name: "apptainer args: an option as a value", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--bind","--bind","/other.sif"]}}}}`,
			wantErr: `apptainer_args option "--bind" without a value`},
		{name: "apptainer args: a trailing value option", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--nv","--bind"]}}}}`,
			wantErr: `apptainer_args option "--bind" without a value`},
		{name: "apptainer args: an empty value", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["-B",""]}}}}`,
			wantErr: `apptainer_args option "-B" without a value`},
		{name: "apptainer args: a lone dash", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["-"]}}}}`,
			wantErr: `apptainer_args element "-"`},
		{name: "apptainer args: an end of options", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--","/other.sif"]}}}}`,
			wantErr: `apptainer_args element "--"`},
		{name: "apptainer args: -B and its value", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["-B","/a:/b","--nv"]}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, apptainerArgs: []string{"-B", "/a:/b", "--nv"}},
		{name: "apptainer args: a word first", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["/other.sif"]}}}}`,
			wantErr: `apptainer_args element "/other.sif", which is not an option or its value`},
		{name: "apptainer args: a word after option=value", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--bind=/a","/other.sif"]}}}}`,
			wantErr: `apptainer_args element "/other.sif"`},
		{name: "apptainer args: two words", json: `{"fsl":{"apps":{"fsl 1":{"version":"1","apptainer_args":["--bind","/a","/other.sif"]}}}}`,
			wantErr: `apptainer_args element "/other.sif"`},
		{name: "entries: visible ones with a command, in key order",
			json: `{"fsl": {"apps": {
				"fsl 6.0.3": {"version": "1"},
				"fsleyesGUI-fsl 6.0.3": {"version": "1", "exec": "fsleyes"},
				"bet-fsl 6.0.3": {"version": "1", "exec": "bet"},
				"hidden-fsl 6.0.3": {"version": "1", "exec": "x", "show_in_applist": false},
				"blank-fsl 6.0.3": {"version": "1", "exec": "  "}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 [] graphical"}, entries: []string{"bet:bet", "fsleyes:fsleyes"}},
		{name: "label with a space",
			json: `{"napari": {"apps": {"napari GUI-napari 0.9.2": {"version": "20250101", "exec": "napari"}}}}`,
			want: []string{"napari/0.9.2 napari_0.9.2_20250101 [] graphical"}, entries: []string{"napari:napari"}},
		{name: "description on every version, whitespace collapsed",
			json: `{"fsl": {"description": " FSL is  a\nlibrary.\t", "apps": {"fsl 1": {"version": "1"}, "fsl 2": {"version": "2"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []", "fsl/2 fsl_2_2 []"}, description: "FSL is a library."},
		{name: "description null", json: `{"fsl": {"description": null, "apps": {"fsl 1": {"version": "1"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}},
		{name: "description cleaned of escapes and format characters",
			json: `{"fsl": {"description": "a \u200b b\u001b[31m red\u00ad", "apps": {"fsl 1": {"version": "1"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, description: "a b red"},
		{name: "description: an escape sequence holding a space goes whole",
			json: `{"fsl": {"description": "a \u001b]0;hidden title\u0007 b", "apps": {"fsl 1": {"version": "1"}}}}`,
			want: []string{"fsl/1 fsl_1_1 []"}, description: "a b"},
		{name: "description not a string", json: `{"fsl": {"description": 1, "apps": {"fsl 1": {"version": "1"}}}}`,
			wantErr: "cannot unmarshal number"},
		{name: "image names the container",
			json: `{"amico": {"apps": {"amico 2.1.0 arm64":
				{"version": "20260512", "image": "amico_2.1.0_arm64", "show_in_applist": false}}}}`,
			want: []string{"amico/2.1.0_arm64 amico_2.1.0_arm64_20260512 [] hidden"}},
		{name: "architecture of another machine hidden", arch: "amd64",
			json: `{"amico": {"apps": {"amico 2.1.0 arm64": {"version": "20260512", "image": "amico_2.1.0_arm64", "architecture": "aarch64"}}}}`,
			want: []string{"amico/2.1.0_arm64 amico_2.1.0_arm64_20260512 [] hidden"}},
		{name: "architecture of this machine shown", arch: "arm64",
			json: `{"amico": {"apps": {"amico 2.1.0 arm64": {"version": "20260512", "image": "amico_2.1.0_arm64", "architecture": "AArch64"}}}}`,
			want: []string{"amico/2.1.0_arm64 amico_2.1.0_arm64_20260512 []"}},
		{name: "x86_64 names amd64", arch: "amd64",
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "x86_64"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 []"}},
		{name: "Go's name arm64", arch: "arm64",
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "arm64"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 []"}},
		{name: "an entry for another machine adds no launcher", arch: "amd64",
			json: `{"fsl": {"apps": {
				"fsleyesGUI-fsl 6.0.3": {"version": "1", "exec": "fsleyes"},
				"armGUI-fsl 6.0.3": {"version": "1", "exec": "arm", "architecture": "aarch64"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 [] graphical"}, entries: []string{"fsleyes:fsleyes"}},
		{name: "arch word in the tool hides it on another machine", arch: "amd64", archFromNames: true,
			json: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1", "image": "ants_arm64_2.6.5"}}}}`,
			want: []string{"ants_arm64/2.6.5 ants_arm64_2.6.5_1 [] hidden"}},
		{name: "arch word in the tool shown on that machine", arch: "arm64", archFromNames: true,
			json: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1", "image": "ants_arm64_2.6.5"}}}}`,
			want: []string{"ants_arm64/2.6.5 ants_arm64_2.6.5_1 []"}},
		{name: "arch word in the key", arch: "amd64", archFromNames: true,
			json: `{"fsl": {"apps": {"fsl 6.0.3-AArch64": {"version": "1"}}}}`,
			want: []string{"fsl/6.0.3-AArch64 fsl_6.0.3-AArch64_1 [] hidden"}},
		{name: "x64 word hidden on arm64", arch: "arm64", archFromNames: true,
			json: `{"demo.x64": {"apps": {"demo.x64 1.0": {"version": "1"}}}}`,
			want: []string{"demo.x64/1.0 demo.x64_1.0_1 [] hidden"}},
		{name: "x64 word shown on amd64", arch: "amd64", archFromNames: true,
			json: `{"demo.x64": {"apps": {"demo.x64 1.0": {"version": "1"}}}}`,
			want: []string{"demo.x64/1.0 demo.x64_1.0_1 []"}},
		{name: "x86_64 word hidden on arm64", arch: "arm64", archFromNames: true,
			json: `{"demo_x86_64": {"apps": {"demo_x86_64 1.0": {"version": "1"}}}}`,
			want: []string{"demo_x86_64/1.0 demo_x86_64_1.0_1 [] hidden"}},
		{name: "amd64 word hidden on arm64", arch: "arm64", archFromNames: true,
			json: `{"demo-amd64": {"apps": {"demo-amd64 1.0": {"version": "1"}}}}`,
			want: []string{"demo-amd64/1.0 demo-amd64_1.0_1 [] hidden"}},
		{name: "amd64 word shown on amd64", arch: "amd64", archFromNames: true,
			json: `{"demo-amd64": {"apps": {"demo-amd64 1.0": {"version": "1"}}}}`,
			want: []string{"demo-amd64/1.0 demo-amd64_1.0_1 []"}},
		{name: "arch letters inside a word are no arch word", arch: "amd64", archFromNames: true,
			json: `{"swarm64": {"apps": {"swarm64 1.0": {"version": "1"}}}, "demo_arm64v8": {"apps": {"demo_arm64v8 1.0": {"version": "1"}}}}`,
			want: []string{"demo_arm64v8/1.0 demo_arm64v8_1.0_1 []", "swarm64/1.0 swarm64_1.0_1 []"}},
		{name: "amd64 letters inside a word are no arch word", arch: "arm64", archFromNames: true,
			json: `{"xamd64": {"apps": {"xamd64 1.0": {"version": "1"}}}}`,
			want: []string{"xamd64/1.0 xamd64_1.0_1 []"}},
		{name: "arch word in the image only", arch: "amd64", archFromNames: true,
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "image": "fsl_6.0.3_arm64"}}}}`,
			want: []string{"fsl/6.0.3_arm64 fsl_6.0.3_arm64_1 [] hidden"}},
		{name: "arch word set off by other punctuation", arch: "amd64", archFromNames: true,
			json: `{"demo@arm64": {"apps": {"demo@arm64 (aarch64)": {"version": "1", "image": "demo@arm64_1.0"}}}}`,
			want: []string{"demo@arm64/1.0 demo@arm64_1.0_1 [] hidden"}},
		{name: "arch word in the tool only", arch: "amd64", archFromNames: true,
			json: `{"ants_arm64": {"apps": {"ants 2.6.5": {"version": "1"}}}}`,
			want: []string{"ants_arm64/2.6.5 ants_arm64_2.6.5_1 [] hidden"}},
		{name: "arch word as the key's last word, without the field", arch: "amd64", archFromNames: true,
			json: `{"amico": {"apps": {"amico 2.1.0 arm64": {"version": "1", "image": "amico_2.1.0_arm64"}}}}`,
			want: []string{"amico/2.1.0_arm64 amico_2.1.0_arm64_1 [] hidden"}},
		{name: "architecture field wins over the name", arch: "amd64", archFromNames: true,
			json: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1", "architecture": "x86_64"}}}}`,
			want: []string{"ants_arm64/2.6.5 ants_arm64_2.6.5_1 []"}},
		{name: "arch words ignored when arch_from_names is off", arch: "amd64",
			json: `{"ants_arm64": {"apps": {"ants_arm64 2.6.5": {"version": "1"}}}}`,
			want: []string{"ants_arm64/2.6.5 ants_arm64_2.6.5_1 []"}},
		{name: "architecture any shown", arch: "arm64",
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "noarch"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 []"}},
		{name: "x86-64 names amd64", arch: "amd64",
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "X86-64"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 []"}},
		{name: "x86-64 word hidden on arm64", arch: "arm64", archFromNames: true,
			json: `{"demo-x86-64": {"apps": {"demo-x86-64 1.0": {"version": "1"}}}}`,
			want: []string{"demo-x86-64/1.0 demo-x86-64_1.0_1 [] hidden"}},
		{name: "words for both machines shown on amd64", arch: "amd64", archFromNames: true,
			json: `{"demo_arm64_x86_64": {"apps": {"demo_arm64_x86_64 1.0": {"version": "1"}}}}`,
			want: []string{"demo_arm64_x86_64/1.0 demo_arm64_x86_64_1.0_1 []"}},
		{name: "words for both machines shown on arm64", arch: "arm64", archFromNames: true,
			json: `{"demo_x86_64_arm64": {"apps": {"demo_x86_64_arm64 1.0": {"version": "1"}}}}`,
			want: []string{"demo_x86_64_arm64/1.0 demo_x86_64_arm64_1.0_1 []"}},
		{name: "a word for any machine in a name is no arch word", arch: "amd64", archFromNames: true,
			json: `{"all_arm64": {"apps": {"all_arm64 1.0": {"version": "1"}}}}`,
			want: []string{"all_arm64/1.0 all_arm64_1.0_1 [] hidden"}},
		{name: "an arch word cannot span two names", arch: "amd64", archFromNames: true, armWords: []string{"demo demo"},
			json: `{"demo": {"apps": {"demo 1.0": {"version": "1"}}}}`,
			want: []string{"demo/1.0 demo_1.0_1 []"}},
		{name: "an arch word found after letters that join it", arch: "amd64", archFromNames: true,
			json: `{"swarm64": {"apps": {"swarm64 1.0": {"version": "1", "image": "swarm64_1.0_arm64"}}}}`,
			want: []string{"swarm64/1.0_arm64 swarm64_1.0_arm64_1 [] hidden"}},
		{name: "unknown architecture hidden, even on that machine", arch: "riscv64",
			json: `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1", "architecture": "riscv64"}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 [] hidden"}},
		{name: "visible if any entry is",
			json: `{"fsl": {"apps": {
				"fsl 6.0.3": {"version": "1", "show_in_applist": false},
				"fsleyesGUI-fsl 6.0.3": {"version": "1", "show_in_applist": true}}}}`,
			want: []string{"fsl/6.0.3 fsl_6.0.3_1 []"}},
		{name: "sorted by tool, then by version",
			json: `{"fsl": {"apps": {"fsl 6.0.10": {"version": "2"}, "fsl 6.0.9": {"version": "1"}}},
				"afni": {"apps": {"afni 21.2.00": {"version": "3"}}}}`,
			want: []string{"afni/21.2.00 afni_21.2.00_3 []", "fsl/6.0.9 fsl_6.0.9_1 []", "fsl/6.0.10 fsl_6.0.10_2 []"}},
		{name: "conflicting build dates",
			json:    `{"fsl": {"apps": {"fsl 6.0.3": {"version": "1"}, "fsleyesGUI-fsl 6.0.3": {"version": "2"}}}}`,
			wantErr: "catalog lists fsl/6.0.3 with build dates "},
		{name: "key without a version", json: `{"fsl": {"apps": {"fsl": {"version": "1"}}}}`,
			wantErr: `catalog entry "fsl" has no version`},
		{name: "key ending in a space", json: `{"fsl": {"apps": {"fsl ": {"version": "1"}}}}`,
			wantErr: `catalog entry "fsl " has no version`},
		{name: "image without a version", json: `{"fsl": {"apps": {"fsl x": {"version": "1", "image": "fsl_"}}}}`,
			wantErr: `catalog entry "fsl x" has no version`},
		{name: "image for another tool", json: `{"fsl": {"apps": {"fsl 1.0": {"version": "1", "image": "notfsl_1.0"}}}}`,
			wantErr: `catalog entry "fsl 1.0" has image "notfsl_1.0", which does not start with "fsl_"`},
		{name: "no build date", json: `{"fsl": {"apps": {"fsl 6.0.3": {"exec": ""}}}}`,
			wantErr: `catalog entry "fsl 6.0.3" has no build date`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.arch != "" {
				old := hostArch
				hostArch = tt.arch
				t.Cleanup(func() { hostArch = old })
			}
			path := filepath.Join(t.TempDir(), "apps.json")
			if tt.json != "" {
				if err := os.WriteFile(path, []byte(tt.json), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.dir {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			rule, err := readArchRule(config{})
			if err != nil {
				t.Fatal(err)
			}
			rule.fromNames = tt.archFromNames
			if tt.armWords != nil {
				rule.other = tt.armWords
			}
			containers, err := loadCatalog(path, false, rule)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				prefix := "reading catalog " + path + ": "
				switch {
				case tt.dir:
					// os errors are *fs.PathError, which already include the path.
					prefix = "reading catalog: "
				case tt.json == "":
					prefix = "no catalog at " + path + "; run 'sciget refresh'"
				}
				if !strings.HasPrefix(err.Error(), prefix) {
					t.Errorf("error = %q, want it to start with %q", err, prefix)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range containers {
				if !slices.Equal(c.licences, tt.licences) || !slices.Equal(c.dois, tt.dois) {
					t.Errorf("metadata = %v, %v, want %v, %v", c.licences, c.dois, tt.licences, tt.dois)
				}
				if tt.entries != nil {
					var got []string
					for _, e := range c.entries {
						got = append(got, e.label+":"+e.exec)
					}
					if !slices.Equal(got, tt.entries) {
						t.Errorf("entries = %q, want %q", got, tt.entries)
					}
				}
				if c.description != tt.description {
					t.Errorf("description = %q, want %q", c.description, tt.description)
				}
				if c.published != tt.published {
					t.Errorf("published = %+v, want %+v", c.published, tt.published)
				}
				if !slices.Equal(c.apptainerArgs, tt.apptainerArgs) {
					t.Errorf("apptainer args = %q, want %q", c.apptainerArgs, tt.apptainerArgs)
				}
				if !slices.Equal(c.passEnv, tt.passEnv) {
					t.Errorf("passEnv = %q, want %q", c.passEnv, tt.passEnv)
				}
				s := fmt.Sprintf("%s %s %v", c.name(), c.fileName(), c.categories)
				if c.graphical {
					s += " graphical"
				}
				if c.hidden {
					s += " hidden"
				}
				got = append(got, s)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("containers = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadContainers(t *testing.T) {
	use := []catalog{{Name: "neuro", URL: exampleURL("neuro"), Use: true}}
	two := []catalog{{Name: "neuro", URL: exampleURL("neuro"), Use: true}, {Name: "extra", URL: exampleURL("extra"), Use: true}}
	off := []catalog{{Name: "neuro", URL: exampleURL("neuro"), Use: true}, {Name: "extra", URL: exampleURL("extra")}}
	const fsl = `{"fsl": {"apps": {"fsl 1": {"version": "1"}}}}`
	for _, tt := range []struct {
		name         string
		catalogs     []catalog
		apps         map[string]string // apps.json by catalog; a catalog without one is not downloaded
		catalogName  string            // the --catalog given
		wantIs       error
		wantName     string // the catalogError's name
		missing      bool   // a notDownloadedError
		incomplete   bool   // neuro's folder has the incomplete marker
		wantErr      string
		want         int
		wantShadowed int
	}{
		{name: "no catalogs and no cache folder", wantIs: errNoCatalogs},
		{name: "none in use", catalogs: []catalog{{Name: "neuro", URL: exampleURL("neuro")}}, wantIs: errNoneInUse},
		{name: "not downloaded", catalogs: use, wantName: "neuro", missing: true},
		{name: "broken", catalogs: use, apps: map[string]string{"neuro": "{"}, wantName: "neuro"},
		{name: "read", catalogs: use, apps: map[string]string{"neuro": fsl}, want: 1},
		{name: "a refresh left incomplete", catalogs: use, apps: map[string]string{"neuro": fsl}, incomplete: true,
			wantErr: `catalog "neuro" was not fully refreshed; run: sciget refresh`},
		{name: "a name another catalog has is shadowed", catalogs: two, apps: map[string]string{"neuro": fsl, "extra": fsl},
			want: 2, wantShadowed: 1},
		{name: "--catalog reads that catalog alone, nothing shadowed", catalogs: two,
			apps: map[string]string{"neuro": fsl, "extra": fsl}, catalogName: "extra", want: 1},
		{name: "--catalog ignores another catalog not downloaded", catalogs: two,
			apps: map[string]string{"neuro": fsl}, catalogName: "neuro", want: 1},
		{name: "--catalog ignores another catalog that is broken", catalogs: two,
			apps: map[string]string{"neuro": fsl, "extra": "{"}, catalogName: "neuro", want: 1},
		{name: "--catalog of an empty catalog", catalogs: two,
			apps: map[string]string{"neuro": fsl, "extra": "{}"}, catalogName: "extra"},
		{name: "--catalog not added", catalogs: use, apps: map[string]string{"neuro": fsl}, catalogName: "nope",
			wantErr: `no catalog named "nope"; run 'sciget catalog list'`},
		{name: "--catalog with no catalogs", catalogName: "nope", wantErr: `no catalog named "nope"`},
		{name: "--catalog not in use", catalogs: off, apps: map[string]string{"neuro": fsl, "extra": fsl}, catalogName: "extra",
			wantErr: `catalog "extra" is not in use; run: sciget catalog use extra`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("SCIGET_CONFIG", filepath.Join(base, "config.json"))
			cacheDir := filepath.Join(base, "cache")
			if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{"cache_dir": cacheDir}); err != nil {
				t.Fatal(err)
			}
			path, err := catalogListPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := writeCatalogList(path, tt.catalogs, false); err != nil {
				t.Fatal(err)
			}
			for _, cat := range tt.catalogs {
				apps, ok := tt.apps[cat.Name]
				if !ok {
					continue
				}
				dir := cat.dir(cacheDir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(apps), 0o600); err != nil {
					t.Fatal(err)
				}
				if tt.incomplete {
					if err := os.WriteFile(filepath.Join(dir, "incomplete"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := readContainers(tt.catalogName)
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.wantErr)) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			if tt.wantIs == nil && tt.wantErr == "" && tt.wantName == "" && err != nil {
				t.Fatal(err)
			}
			var catErr *catalogError
			if errors.As(err, &catErr) != (tt.wantName != "") || tt.wantName != "" && catErr.name != tt.wantName {
				t.Errorf("error = %v, want a catalogError named %q", err, tt.wantName)
			}
			var missing *notDownloadedError
			if errors.As(err, &missing) != tt.missing {
				t.Errorf("error = %v, want notDownloadedError %v", err, tt.missing)
			}
			if len(got) != tt.want {
				t.Errorf("read %d containers, want %d", len(got), tt.want)
			}
			shadowed := 0
			for _, c := range got {
				if c.shadowed {
					shadowed++
				}
				if tt.catalogName != "" && c.catalog != tt.catalogName {
					t.Errorf("container %s from catalog %q, want %q", c.name(), c.catalog, tt.catalogName)
				}
			}
			if shadowed != tt.wantShadowed {
				t.Errorf("%d shadowed, want %d", shadowed, tt.wantShadowed)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{name: "equal", a: "6.0.3", b: "6.0.3"},
		{name: "numbers, not text", a: "6.0.9", b: "6.0.10", want: -1},
		{name: "numbers, not text, reversed", a: "6.0.10", b: "6.0.9", want: 1},
		{name: "shorter first", a: "1.2", b: "1.2.1", want: -1},
		{name: "leading zeros", a: "21.02", b: "21.2"},
		{name: "text compared as text", a: "1.0rc1", b: "1.0rc2", want: -1},
		{name: "prefix", a: "v1.0.20240202", b: "v1.0.20250101", want: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := compareVersions(tt.a, tt.b); got != tt.want {
				t.Errorf("compareVersions(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestLookupContainer(t *testing.T) {
	for _, tt := range []struct {
		name        string
		query       string
		catalogName string
		wantCatalog string
		wantErr     string
	}{
		{name: "first wins", query: "fsl/6.0.3", wantCatalog: "neuro"},
		{name: "unknown version", query: "fsl/9", wantErr: "no container named \"fsl/9\"; to list versions, run: sciget find fsl;"},
		{name: "unknown tool", query: "spm", wantErr: "no container named \"spm\"; to list versions, run: sciget find spm;"},
		{name: "hint names the catalog given", query: "fsl/9", catalogName: "extra",
			wantErr: "no container named \"fsl/9\"; to list versions, run: sciget find --catalog extra fsl;"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := lookupContainer(testContainers, tt.query, tt.catalogName)
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.catalog != tt.wantCatalog {
				t.Errorf("catalog = %q, want %q", got.catalog, tt.wantCatalog)
			}
		})
	}
}

func TestPrintable(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
	}{
		{name: "plain", in: "itksnap 4.4.0", want: "itksnap 4.4.0"},
		{name: "whole escape sequence", in: "evil\x1b[2Jname", want: "evilname"},
		{name: "colour codes", in: "\x1b[31merror\x1b[0m: x", want: "error: x"},
		{name: "OSC title", in: "a\x1b]0;title\x07b", want: "ab"},
		{name: "bidi override and zero width", in: "a\u202eb\u200bc", want: "abc"},
		{name: "newline and tab", in: "a\nb\tc", want: "abc"},
		{name: "DEL and C1", in: "a\x7fb\u0085c\u009bd", want: "abcd"},
		{name: "unicode kept", in: "Zürich › ✓", want: "Zürich › ✓"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := printable(tt.in); got != tt.want {
				t.Errorf("printable(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestEntryLabel(t *testing.T) {
	for _, tt := range []struct {
		name, key, tool, want string
	}{
		{name: "standard GUI suffix", key: "fsleyesGUI-fsl 6.0.3", tool: "fsl", want: "fsleyes"},
		{name: "space before GUI", key: "napari GUI-napari 0.9.2", tool: "napari", want: "napari"},
		{name: "hyphenated OMOP GUI label", key: "Rabbit-in-a-HatGUI-whiterabbit 1.0.0", tool: "whiterabbit", want: "Rabbit-in-a-Hat"},
		{name: "hyphenated webapp label", key: "ohdsi-shinyGUI-ohdsihades 1.23.0", tool: "ohdsihades", want: "ohdsi-shiny"},
		{name: "hyphenated non-GUI launcher", key: "usagi-build-index-usagi 1.4.3", tool: "usagi", want: "usagi-build-index"},
		{name: "spaces around GUI before tool", key: "Rabbit-in-a-Hat GUI -whiterabbit 1.0.0", tool: "whiterabbit", want: "Rabbit-in-a-Hat"},
		{name: "hyphenated tool name", key: "ohdsi-shinyGUI-ohdsi-hades 1.23.0", tool: "ohdsi-hades", want: "ohdsi-shiny"},
		{name: "architecture suffix in key", key: "usagiGUI-usagi 1.4.3 arm64", tool: "usagi", want: "usagi"},
		{name: "empty label after GUI removal", key: "GUI-fsl 6.0.3", tool: "fsl", want: ""},
		{name: "fallback on case mismatch", key: "Rabbit-in-a-HatGUI-WhiteRabbit 1.0.0", tool: "whiterabbit", want: "Rabbit"},
		{name: "fallback on simple case mismatch", key: "fooGUI-Fsl 1", tool: "fsl", want: "foo"},
		{name: "key without version falls back to first hyphen", key: "whiteRabbitGUI-whiterabbit", tool: "whiterabbit", want: "whiteRabbit"},
		{name: "label itself containing tool segment uses last anchor", key: "my-fsl GUI-fsl 6.0.3", tool: "fsl", want: "my-fsl"},
		{name: "no hyphen in key", key: "usagi 1.4.3", tool: "usagi", want: "usagi 1.4.3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := entryLabel(tt.key, tt.tool); got != tt.want {
				t.Errorf("entryLabel(%q, %q) = %q, want %q", tt.key, tt.tool, got, tt.want)
			}
		})
	}
}

func TestReadContainersMergesPassEnv(t *testing.T) {
	base := t.TempDir()
	t.Setenv("SCIGET_CONFIG", filepath.Join(base, "config.json"))
	cacheDir := filepath.Join(base, "cache")
	if err := writeConfig(os.Getenv("SCIGET_CONFIG"), map[string]string{"cache_dir": cacheDir}); err != nil {
		t.Fatal(err)
	}
	cat := catalog{Name: "neurodesk-omop", URL: exampleURL("omop"), Use: true}
	path, err := catalogListPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCatalogList(path, []catalog{cat}, false); err != nil {
		t.Fatal(err)
	}
	dir := cat.dir(cacheDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const catJSON = `{"schemaVersion": 1, "appJsonUrl": "apps.json", "passEnv": ["PGHOST", "WEBAPI_URL"]}`
	const appsJSON = `{
		"usagi": {"apps": {"usagi 1.4.3": {"version": "20261220", "pass_env": ["USAGI_INDEX_DIR", "PGHOST"]}}},
		"dbt": {"apps": {"dbt 1.12.8": {"version": "20261220", "pass_env": ["DBT_PROFILES_DIR"]}}}
	}`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(catJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(appsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cs, err := readContainers("")
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("got %d containers, want 2", len(cs))
	}
	// Sorted by tool: dbt, then usagi.
	if want := []string{"PGHOST", "WEBAPI_URL", "DBT_PROFILES_DIR"}; !slices.Equal(cs[0].passEnv, want) {
		t.Errorf("dbt passEnv = %q, want %q", cs[0].passEnv, want)
	}
	if want := []string{"PGHOST", "WEBAPI_URL", "USAGI_INDEX_DIR"}; !slices.Equal(cs[1].passEnv, want) {
		t.Errorf("usagi passEnv = %q, want %q", cs[1].passEnv, want)
	}
}

func TestSplitCatalogArgs(t *testing.T) {
	tests := []struct {
		name             string
		args             []string
		allowed, ignored []string
		wantErr          string
	}{
		{name: "none"},
		{name: "the FUSE device", args: []string{"--bind", "/dev/fuse"}, allowed: []string{"--bind", "/dev/fuse"}},
		{name: "the FUSE device, short", args: []string{"-B", "/dev/fuse"}, allowed: []string{"-B", "/dev/fuse"}},
		{name: "the FUSE device, joined", args: []string{"--bind=/dev/fuse"}, allowed: []string{"--bind=/dev/fuse"}},
		{name: "other binds", args: []string{"--bind", "/etc", "-B", "/a:/b", "--bind=/c", "--bind", "/dev/fuse,/etc", "--bind", "/dev/fuse:/x", "--bind", "/dev/fuse/", "--bind="},
			ignored: []string{"--bind", "/etc", "-B", "/a:/b", "--bind=/c", "--bind", "/dev/fuse,/etc", "--bind", "/dev/fuse:/x", "--bind", "/dev/fuse/", "--bind="}},
		{name: "a short bind joined to its value", args: []string{"-B/dev/fuse", "-B=/etc"}, ignored: []string{"-B/dev/fuse", "-B=/etc"}},
		{name: "flags", args: []string{"--nv", "--rocm", "--ipc", "--writable-tmpfs", "--containall", "--no-home", "--cleanenv"},
			allowed: []string{"--nv", "--rocm", "--ipc", "--writable-tmpfs", "--containall", "--no-home", "--cleanenv"}},
		{name: "a flag with a value", args: []string{"--cleanenv=false"}, ignored: []string{"--cleanenv=false"}},
		{name: "a folder and a network", args: []string{"--pwd", "/opt", "--cwd=/opt", "--net", "--network", "none", "--network=a,b"},
			allowed: []string{"--pwd", "/opt", "--cwd=/opt", "--net", "--network", "none", "--network=a,b"}},
		{name: "values that are not valid", args: []string{"--pwd", "a/../b", "--network", "../x"}, ignored: []string{"--pwd", "a/../b", "--network", "../x"}},
		{name: "options not accepted, among ones that are", args: []string{"--nv", "--env", "A=1", "--ipc", "--env=B=2", "--fakeroot", "--overlay", "/x", "--bind", "/dev/fuse"},
			allowed: []string{"--nv", "--ipc", "--bind", "/dev/fuse"}, ignored: []string{"--env", "A=1", "--env=B=2", "--fakeroot", "--overlay", "/x"}},
		{name: "an option not accepted, last", args: []string{"--env"}, ignored: []string{"--env"}},
		{name: "two words after an option", args: []string{"--env", "A=1", "/other.sif"}, wantErr: `apptainer_args element "/other.sif"`},
		{name: "a word after a flag", args: []string{"--nv", "/other.sif"}, wantErr: `apptainer_args element "/other.sif"`},
		{name: "no value", args: []string{"--pwd", "--nv"}, wantErr: `apptainer_args option "--pwd" without a value`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed, ignored, err := splitCatalogArgs(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(allowed, tt.allowed) || !slices.Equal(ignored, tt.ignored) {
				t.Errorf("got %q, %q, %v; want %q, %q", allowed, ignored, err, tt.allowed, tt.ignored)
			}
		})
	}
}

// An option that is not accepted costs its own container the option, not
// the catalog its containers.
func TestParseCatalogKeepsEntriesWithIgnoredArgs(t *testing.T) {
	cs, err := parseCatalog([]byte(`{"fsl":{"apps":{
		"fsl 1":{"version":"1","apptainer_args":["--env","A=1","--nv"]},
		"fsl 2":{"version":"1"}}}}`), archRule{})
	if err != nil || len(cs) != 2 {
		t.Fatalf("got %d containers, %v; want 2", len(cs), err)
	}
	s, err := readLaunchSettings(config{}, "exec", cs[0])
	if err != nil || !slices.Equal(s.catalog, []string{"--nv"}) || !slices.Equal(s.ignored, []string{"--env", "A=1"}) {
		t.Errorf("catalog, ignored = %q, %q, %v", s.catalog, s.ignored, err)
	}
	s, err = readLaunchSettings(config{overrides: map[string]string{"use_catalog_args": "false"}}, "exec", cs[0])
	if err != nil || len(s.catalog) != 0 || len(s.ignored) != 0 {
		t.Errorf("use_catalog_args false: catalog, ignored = %q, %q, %v; want none", s.catalog, s.ignored, err)
	}
}
