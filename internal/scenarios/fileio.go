package scenarios

import "os"

// openFile wraps os.Open so tests could swap it if needed.
var openFile = os.Open
