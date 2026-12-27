# adam

A high-performance CLI download manager written in Go.

`adam` is designed to download files with **multiple parallel workers** using **HTTP range requests**. It bypasses the single-threaded bottleneck of standard browsers/tools by splitting files into chunks and downloading them concurrently, maximizing available bandwidth.

## Features

- **Parallel Chunk Downloading:** Splits files into multiple parts using HTTP Range headers to saturate the connection, writing straight into a preallocated file (no merge pass).
- **Resumable Downloads:** State tracking allows you to pause and resume downloads without restarting from zero.
- **Concurrency Control:** Efficiently manages Go routines to handle multiple worker threads.
- **Cross-Platform:** Single binary executable for Linux, Windows, and macOS.

## Installation

### Option 1: Using Go (Recommended)
If you have Go 1.25 or newer installed, you can install `adam` directly:

~~~bash
go install github.com/anuraggr/adam@latest
~~~
*Make sure your `$(go env GOPATH)/bin` is in your system `PATH`.*

### Option 2: Build from Source
Requires Go 1.25 or newer.
~~~bash
git clone https://github.com/anuraggr/adam.git
cd adam
go build -o adam
~~~

## Usage

**Start Download:**
~~~bash
adam <url>
~~~

**Headless (no TUI, for scripts):**
~~~bash
adam <url> -q
~~~

**Options:** `-o <name>` for a custom filename, `-w <workers>` for the number of workers (default 8).

**Update the URL of a paused download** (e.g. when a signed link expired):
~~~bash
adam update <filename> <new_url>
~~~

**View the status of all current and past downloads:**
~~~bash
adam ls
~~~

**Resume a download:**
~~~bash
adam resume <filename>
~~~

**Delete a download session:**
~~~bash
adam rm <filename>
~~~

## Architecture

~~~mermaid
graph TD
    Server[Remote Server]
    subgraph adam_Client [adam Client]
        W1[Worker 1: Bytes 0-25%]
        W2[Worker 2: Bytes 26-50%]
        W3[Worker 3: Bytes 51-75%]
        W4[Worker 4: Bytes 76-100%]
        DL[Preallocated download file]
    end
    
    Server -- Range Request --> W1
    Server -- Range Request --> W2
    Server -- Range Request --> W3
    Server -- Range Request --> W4
    W1 --> DL
    W2 --> DL
    W3 --> DL
    W4 --> DL
    DL --> Disk[(Local Disk)]
~~~
