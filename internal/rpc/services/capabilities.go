package services

import (
	"context"
	"slices"
	"sync"

	"connectrpc.com/connect"
	"github.com/discohaus/discopanel/pkg/config"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// Only expose the panel contract. Agent and third-party descriptors share the registry.
var panelProcedures = sync.OnceValue(func() []string {
	var paths []string
	protoregistry.GlobalFiles.RangeFilesByPackage("discopanel.v1", func(file protoreflect.FileDescriptor) bool {
		services := file.Services()
		for i := range services.Len() {
			service := services.Get(i)
			methods := service.Methods()
			for j := range methods.Len() {
				paths = append(paths, "/"+string(service.FullName())+"/"+string(methods.Get(j).Name()))
			}
		}
		return true
	})
	slices.Sort(paths)
	return paths
})

// GetCapabilities reports the compiled API independently of the caller's permissions.
func (*SupportService) GetCapabilities(context.Context, *connect.Request[v1.GetCapabilitiesRequest]) (*connect.Response[v1.GetCapabilitiesResponse], error) {
	return connect.NewResponse(&v1.GetCapabilitiesResponse{
		SchemaVersion:        1,
		SupportedApiVersions: []uint32{1},
		Capabilities:         slices.Clone(panelProcedures()),
		Version:              config.AppVersion(),
	}), nil
}
