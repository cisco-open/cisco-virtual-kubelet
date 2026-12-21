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

import { readFileSync } from "node:fs";
import { join } from "node:path";
import Examples from "@/components/Examples";
import Navbar from "@/components/Navbar";
import Hero from "@/components/Hero";
import Features from "@/components/Features";
import Architecture from "@/components/Architecture";
import GetStarted from "@/components/GetStarted";
import Footer from "@/components/Footer";

const examples = [
  {
    label: "IOS XE",
    file: "interface-loopback.yaml",
    title: "Configure a loopback",
    detail: "Choose an unused interface number and address on a lab router. Match the device name and namespace to your CiscoDevice. A live apply writes running configuration, even in drift reporting mode.",
    guide: "ios-xe/",
  },
  {
    label: "NX-OS",
    file: "nxos-vlan.yaml",
    title: "Name a VLAN on a Nexus switch",
    detail: "This Beta example manages one VLAN through NX-API REST. Check the supported release, choose a free VLAN and save the current switch configuration before applying.",
    guide: "nx-os/",
  },
  {
    label: "Show version",
    file: "show-version.yaml",
    title: "Read the software version",
    detail: "New to CVK? Target an enrolled IOS XE device with a read-only DeviceOperation. Check its output in Kubernetes within five minutes of completion.",
    guide: "observe/#show-the-software-version",
  },
  {
    label: "Telemetry",
    file: "interface-counters.yaml",
    title: "Sample interface counters",
    detail: "Collect IOS XE interface statistics every 30 seconds. Set up gNMI on the device and an OpenTelemetry destination for the worker first.",
    guide: "observe/#collect-interface-counters",
  },
  {
    label: "Catalyst AP",
    file: "ap-hello.yaml",
    title: "Host an app on an access point",
    detail: "December introduced opt-in Catalyst AP hosting in Alpha. Enroll the AP with trusted CAF HTTPS first. Use one container and replace the example URL with a compatible, prebuilt IOx package.",
    guide: "apps/#catalyst-ap-alpha",
  },
].map((example) => ({
  ...example,
  yaml: readFileSync(join(process.cwd(), "..", "examples", "manifests", example.file), "utf8"),
}));

export default function Home() {
  return (
    <>
      <a href="#main-content" className="skip-link">Skip to content</a>
      <Navbar />
      <main id="main-content">
        <Hero />
        <div className="section-divider" />
        <Features />
        <div className="section-divider" />
        <Architecture />
        <div className="section-divider" />
        <Examples examples={examples} />
        <div className="section-divider" />
        <GetStarted />
      </main>
      <Footer />
    </>
  );
}
