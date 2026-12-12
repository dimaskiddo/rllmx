package rtk

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const buildKitHead = `#0 building with "default" instance using docker driver

#1 [internal] load build definition from Dockerfile
#1 transferring dockerfile: 312B done
#1 DONE 0.0s

#2 [internal] load metadata for docker.io/library/node:20
#2 DONE 1.2s

#3 [1/4] FROM docker.io/library/node:20@sha256:abcdef
#3 resolve docker.io/library/node:20@sha256:abcdef done
`

func buildKitFrames(step int, sha string, n int) string {
	return rows(n, func(i int) string {
		done := ""
		if i == n-1 {
			done = " done"
		}
		return fmt.Sprintf("#%d sha256:%s %d.00MB / %d.00MB %d.%ds%s", step, sha, (i+1)*4, n*4, i/2, i%10, done)
	})
}

var reBuildKitNoise = regexp.MustCompile(`^#\d+ (DONE [\d.]+s|transferring (context|dockerfile): .* done|sha256:[0-9a-f]+ \S+ / \S+ [\d.]+s( done)?|extracting sha256:[0-9a-f]+.*)$`)

func TestABuildKitLogKeepsEveryStepHeaderOutputLineAndErrorBlock(t *testing.T) {
	in := buildKitHead +
		buildKitFrames(3, "aaa111", 12) + buildKitFrames(3, "bbb222", 12) +
		"#3 extracting sha256:aaa111 0.5s done\n#3 extracting sha256:bbb222 0.4s done\n#3 DONE 3.0s\n\n" +
		"#4 [2/4] RUN npm ci\n#4 0.512 npm warn deprecated left-pad@1.0.0\n#4 1.801 added 200 packages in 2s\n#4 DONE 5.1s\n\n" +
		"#5 [3/4] RUN npm run build\n#5 CACHED\n\n" +
		"#6 [4/4] RUN npm run build:prod\n#6 1.2 src/a.ts(3,5): error TS2322: Type 'string' is not assignable\n#6 ERROR: process \"/bin/sh -c npm run build:prod\" did not complete successfully: exit code: 1\n" +
		"------\n > [4/4] RUN npm run build:prod:\n1.2 src/a.ts(3,5): error TS2322: Type 'string' is not assignable\n------\nDockerfile:9\n--------------------\nERROR: failed to solve: process did not complete successfully\n"
	out, hit := Compress(in, "bash")
	if hit != "docker-build" {
		t.Fatalf("hit %q", hit)
	}
	for _, keep := range []string{
		"#3 [1/4] FROM docker.io/library/node:20@sha256:abcdef", "#4 0.512 npm warn deprecated left-pad@1.0.0", "#4 1.801 added 200 packages in 2s",
		"#5 CACHED", "#6 ERROR: process", "------", "Dockerfile:9", "ERROR: failed to solve", "#3 sha256:aaa111 48.00MB / 48.00MB 5.1s done",
		"#3 sha256:bbb222 48.00MB / 48.00MB 5.1s done", "#3 extracting sha256:aaa111 0.5s done", "#2 [internal] load metadata",
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	if strings.Contains(out, "#3 sha256:aaa111 4.00MB") || strings.Contains(out, "DONE 5.1s") || strings.Contains(out, "transferring dockerfile") {
		t.Errorf("progress stayed:\n%s", out)
	}
	assertLossless(t, in, out, func(l string) bool { return reBuildKitNoise.MatchString(l) }, func(string) bool { return false })
}

func TestABuildKitFrameBlockWithNoFinalFrameKeepsItsLastFrame(t *testing.T) {
	in := buildKitHead + rows(20, func(i int) string { return fmt.Sprintf("#3 sha256:aaa111 %d.00MB / 90.00MB %d.0s", i+1, i) }) +
		"#3 ERROR: failed to copy: httpReadSeeker: failed open: unexpected status code\n" + strings.Repeat("filler padding line to pass the minimum\n", 10)
	out, _ := Compress(in, "bash")
	if !strings.Contains(out, "#3 sha256:aaa111 20.00MB / 90.00MB 19.0s") || strings.Contains(out, "#3 sha256:aaa111 19.00MB") || !strings.Contains(out, "failed to copy") {
		t.Fatalf("\n%s", out)
	}
}

func TestADockerPullKeepsTheFinalStateOfEveryLayerAndTheDigest(t *testing.T) {
	ids := []string{"a1b2c3d4e5f6", "0123456789ab", "ffeeddccbbaa"}
	var b strings.Builder
	b.WriteString("Using default tag: latest\nlatest: Pulling from library/app\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "%s: Pulling fs layer\n", id)
	}
	for _, id := range ids {
		fmt.Fprintf(&b, "%s: Waiting\n", id)
	}
	for range 4 {
		for _, id := range ids {
			fmt.Fprintf(&b, "%s: Downloading [==>      ]  12.3MB/45.6MB\n", id)
		}
	}
	for _, id := range ids {
		fmt.Fprintf(&b, "%s: Verifying Checksum\n%s: Download complete\n%s: Extracting [=====>   ]  12.3MB/45.6MB\n%s: Pull complete\n", id, id, id, id)
	}
	b.WriteString("Digest: sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\nStatus: Downloaded newer image for app:latest\n")
	in := b.String()
	out, hit := Compress(in, "bash")
	if hit != "docker-pull" {
		t.Fatalf("hit %q", hit)
	}
	for _, id := range ids {
		if !strings.Contains(out, id+": Pull complete") || strings.Contains(out, id+": Downloading") || strings.Contains(out, id+": Waiting") ||
			strings.Contains(out, id+": Extracting") || strings.Contains(out, id+": Download complete") || strings.Contains(out, id+": Verifying") {
			t.Errorf("layer %s:\n%s", id, out)
		}
	}
	for _, keep := range []string{"Using default tag: latest", "latest: Pulling from library/app", "Digest: sha256:9f86", "Status: Downloaded newer image for app:latest"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q", keep)
		}
	}
}

func TestADockerPullThatFailedKeepsTheLastLineOfTheLayerThatNeverFinished(t *testing.T) {
	var b strings.Builder
	for i := range 3 {
		fmt.Fprintf(&b, "a1b2c3d4e5f6: Pulling fs layer\n0123456789ab: Pulling fs layer\na1b2c3d4e5f6: Downloading [==>  ]  %d.0MB/45.6MB\n0123456789ab: Waiting\n", i+1)
	}
	b.WriteString("0123456789ab: Pull complete\n")
	b.WriteString("error pulling image configuration: download failed after attempts=6: dial tcp: i/o timeout\n")
	in := b.String() + strings.Repeat("padding line so the block clears the minimum size\n", 6)
	out, _ := Compress(in, "bash")
	if !strings.Contains(out, "a1b2c3d4e5f6: Downloading [==>  ]  3.0MB/45.6MB") || strings.Contains(out, "Downloading [==>  ]  1.0MB") || !strings.Contains(out, "error pulling image configuration") {
		t.Fatalf("\n%s", out)
	}
}

func TestSkopeoBlobRowsBecomeOneCount(t *testing.T) {
	in := rows(12, func(i int) string { return fmt.Sprintf("Copying blob sha256:%064x done", i) }) + "Copying config sha256:0000000000000000000000000000000000000000000000000000000000000000 done\nWriting manifest to image destination\n"
	got := buildOutput(in)
	if got != "Copied 13 image blobs\nWriting manifest to image destination" {
		t.Fatalf("%q", got)
	}
}
