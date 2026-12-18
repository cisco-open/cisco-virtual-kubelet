// Copyright 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

"use client";

import { useState } from "react";
import { ArrowRight, Check, Copy, Download, FileCode } from "lucide-react";

type Example = {
  label: string;
  title: string;
  detail: string;
  guide: string;
  file: string;
  yaml: string;
};

const docs = "/cisco-virtual-kubelet/docs/examples/";

export default function Examples({ examples }: { examples: Example[] }) {
  const [selected, setSelected] = useState(0);
  const [message, setMessage] = useState("");
  const example = examples[selected];

  async function copy() {
    try {
      await navigator.clipboard.writeText(example.yaml);
      setMessage("Copied " + example.file);
    } catch {
      setMessage("Select the YAML to copy it, or download the file.");
    }
  }

  return (
    <section id="examples" aria-labelledby="example-heading" className="scroll-mt-20 py-14 md:py-20">
      <div className="max-w-6xl mx-auto px-4 sm:px-6 lg:px-8">
        <p className="text-sm font-medium tracking-wide text-primary mb-3">Examples</p>
        <h2 id="example-heading" className="text-3xl sm:text-4xl md:text-5xl font-bold tracking-tight mb-7">
          Start with a <span className="text-primary">manifest</span>
        </h2>
        <div className="grid gap-6 lg:grid-cols-[2fr_3fr] lg:gap-10">
          <div className="min-w-0">
            <div className="flex flex-wrap gap-2 mb-7 max-w-[24rem]" role="group" aria-label="Choose an example">
              {examples.map(({ file, label }, index) => (
                <button
                  type="button" key={file} aria-pressed={index === selected} aria-controls="manifest"
                  onClick={() => { setSelected(index); setMessage(""); }}
                  className="cursor-pointer rounded-full border border-border px-4 py-2 text-sm text-text-muted hover:text-foreground hover:border-primary/60 aria-pressed:bg-primary/10 aria-pressed:border-primary aria-pressed:text-primary-light focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-primary"
                >
                  {label}
                </button>
              ))}
            </div>
            <div aria-live="polite">
              <h3 className="text-2xl font-semibold mb-3">{example.title}</h3>
              <p className="text-text-muted leading-relaxed">{example.detail}</p>
            </div>
            <p className="text-sm text-text-muted mt-5 mb-2">Edit the file, then check admission without applying changes.</p>
            <code className="block rounded-lg border border-border bg-surface px-3 py-3 font-mono text-xs sm:text-sm break-words">
              kubectl apply --dry-run=server -f {example.file}
            </code>
            <div className="flex flex-wrap gap-x-6 gap-y-3 mt-6 text-sm font-semibold">
              <a className="inline-flex items-center gap-2 text-primary hover:underline" href={docs + example.guide}>
                Follow the walkthrough <ArrowRight className="size-4" aria-hidden="true" />
              </a>
              <a className="hover:underline" href={docs}>All examples</a>
            </div>
          </div>
          <div id="manifest" className="min-w-0 self-start overflow-hidden rounded-2xl border border-border bg-surface/60">
            <div className="flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-border bg-surface-light/50 px-4 py-3 text-sm">
              <span className="mr-auto w-full sm:w-auto inline-flex items-center gap-2 font-mono text-xs sm:text-sm">
                <FileCode className="size-4 text-primary" aria-hidden="true" />{example.file}
              </span>
              <button type="button" className="inline-flex items-center gap-1.5 cursor-pointer hover:text-primary" onClick={copy}>
                {message === "Copied " + example.file ? <Check className="size-4 text-success" aria-hidden="true" /> : <Copy className="size-4" aria-hidden="true" />} Copy
              </button>
              <a href={docs + "manifests/" + example.file} download={example.file}
                className="inline-flex items-center gap-1.5 hover:text-primary">
                <Download className="size-4" aria-hidden="true" /> Download
              </a>
            </div>
            <p role="status" className="text-xs text-primary-light px-4 empty:hidden pt-3">{message}</p>
            <pre key={example.file} tabIndex={0} aria-label={example.file + " YAML"}
              className="overflow-auto max-h-[44rem] p-4 sm:px-6 text-xs sm:text-sm leading-6 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-primary">
              <code>{example.yaml.split(/^( *-? *[a-zA-Z][\w-]*:)/m).map((text, index) =>
                index % 2 ? <span key={index} className="text-primary-light">{text}</span> : text
              )}</code>
            </pre>
          </div>
        </div>
      </div>
    </section>
  );
}
