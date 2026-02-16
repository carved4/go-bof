package main

import (
	"fmt"
	"os"

	"go-bof/pkg/coff"
	"github.com/carved4/net/pkg/net"
)
// this is a test program to grab an ipconfig bof, load it, execute it, and print the output
func main() {
	bofBytes, err := net.DownloadToMemory("https://github.com/carved4/carved/raw/refs/heads/main/build/BOFs/ipconfig.x64.o")
	if err != nil {
		fmt.Println("failed to download bof:", err)
		os.Exit(1)
	}

	fmt.Printf("downloaded %d bof bytes\n", len(bofBytes))

	output, err := coff.LoadBOF(bofBytes, nil)
	if err != nil {
		fmt.Println("failed to execute bof:", err)
		os.Exit(1)
	}

	if output != "" {
		fmt.Println("bof output:")
		fmt.Println(output)
	}
}
