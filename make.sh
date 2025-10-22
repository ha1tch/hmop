#!/bin/bash
# hmop - haitch's monitoring operations
# Single build script for all platforms

set -e

# Colors
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
NC='\033[0m'

# Get script directory
DIR="$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )"
cd "$DIR"

# Parse command
CMD=${1:-build}

case "$CMD" in
    build)
        echo -e "${GREEN}Building hmop...${NC}"
        go build -ldflags="-s -w" -o hmop
        echo -e "${GREEN}✓ Built: ./hmop${NC}"
        ;;
        
    build-nocgo)
        echo -e "${GREEN}Building hmop without CGO...${NC}"
        CGO_ENABLED=0 go build -ldflags="-s -w" -tags nocgo -o hmop-nocgo
        echo -e "${GREEN}✓ Built: ./hmop-nocgo (no CGO dependencies)${NC}"
        ;;
        
    run)
        echo -e "${GREEN}Building and running hmop...${NC}"
        go build -ldflags="-s -w" -o hmop
        ./hmop
        ;;
        
    install)
        echo -e "${GREEN}Installing hmop to /usr/local/bin...${NC}"
        go build -ldflags="-s -w" -o hmop
        sudo install -m 755 hmop /usr/local/bin/
        echo -e "${GREEN}✓ Installed to /usr/local/bin/hmop${NC}"
        ;;
        
    clean)
        echo -e "${YELLOW}Cleaning...${NC}"
        rm -f hmop hmop-*
        echo -e "${GREEN}✓ Clean${NC}"
        ;;
        
    all)
        echo -e "${GREEN}Building hmop for multiple platforms...${NC}"
        
        # Linux
        echo -e "${YELLOW}Building Linux AMD64...${NC}"
        GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o hmop-linux-amd64
        
        echo -e "${YELLOW}Building Linux ARM64...${NC}"
        GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o hmop-linux-arm64
        
        # macOS
        echo -e "${YELLOW}Building macOS AMD64...${NC}"
        GOOS=darwin GOARCH=amd64 go build -ldflags="-s -w" -o hmop-darwin-amd64
        
        echo -e "${YELLOW}Building macOS ARM64...${NC}"
        GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o hmop-darwin-arm64
        
        # BSD
        echo -e "${YELLOW}Building FreeBSD AMD64...${NC}"
        GOOS=freebsd GOARCH=amd64 go build -ldflags="-s -w" -o hmop-freebsd-amd64
        
        echo -e "${GREEN}✓ All builds complete!${NC}"
        ls -lh hmop-*
        ;;
        
    *)
        echo -e "${GREEN}hmop (haitch's monitoring operations)${NC}"
        echo -e "A clean system monitor using native APIs\n"
        echo "Usage: ./make.sh [command]"
        echo ""
        echo "Commands:"
        echo "  build       - Build for current platform (default)"
        echo "  build-nocgo - Build without CGO dependencies"
        echo "  run         - Build and run"
        echo "  install     - Install to /usr/local/bin"
        echo "  clean       - Remove built files"
        echo "  all         - Build for all platforms"
        echo ""
        echo "Examples:"
        echo "  ./make.sh"
        echo "  ./make.sh build-nocgo  # For macOS without Xcode"
        echo "  ./make.sh run"
        echo "  ./make.sh install"
        ;;
esac
