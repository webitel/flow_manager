package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/wlog"
)

var requestGroup singleflight.Group

func (f *FlowManager) GetSchema(domainId int64, id int, updatedAt int64) (schema *model.Schema, err *model.AppError) {
	var v interface{}
	var ok bool
	var doErr error

	if v, ok = f.schemaCache.Get(id); ok {
		schema = v.(*model.Schema)
		if schema.UpdatedAt == updatedAt {
			return schema, nil
		}
	}

	v, doErr, _ = requestGroup.Do(fmt.Sprintf("GetSchema-%d-%d-%d", domainId, id, updatedAt), func() (interface{}, error) {
		res, appErr := f.Store.Schema().Get(context.Background(), domainId, id)
		if appErr != nil {
			return nil, appErr
		}

		return res, nil
	})

	if doErr != nil {
		switch doErr.(type) {
		case *model.AppError:
			err = doErr.(*model.AppError)
		default:
			err = model.NewAppError("App", "app.get_schema.app_err", nil, doErr.Error(), http.StatusInternalServerError)
		}

		return
	}

	schema = v.(*model.Schema)

	wlog.Debug(fmt.Sprintf("add schema \"%s\" [%d] to cache", schema.Name, schema.Id))
	f.schemaCache.AddWithDefaultExpires(id, schema)
	return
}

func (f *FlowManager) GetSchemaById(domainId int64, id int) (*model.Schema, *model.AppError) {

	res, err, _ := requestGroup.Do(fmt.Sprintf("GetSchemaById-%d-%d", domainId, id), func() (interface{}, error) {
		updatedAt, err := f.Store.Schema().GetUpdatedAt(context.Background(), domainId, id)
		if err != nil {
			return nil, err
		}

		return updatedAt, nil
	})

	if err != nil {
		switch err.(type) {
		case *model.AppError:
			return nil, err.(*model.AppError)
		default:
			return nil, model.NewAppError("App", "app.get_schema_by_id.app_err", nil, err.Error(), http.StatusInternalServerError)
		}
	}

	return f.GetSchema(domainId, id, res.(int64))
}

// schemaLoadTimeout bounds a schema read shared by GetSchemaByIdContext callers.
const schemaLoadTimeout = 10 * time.Second

// GetSchemaByIdContext shares one read per schema between concurrent callers and
// keeps the schema cache. The read has its own timeout, so a canceled caller
// stops waiting without failing the others.
func (f *FlowManager) GetSchemaByIdContext(ctx context.Context, domainId int64, id int) (*model.Schema, *model.AppError) {
	ch := requestGroup.DoChan(fmt.Sprintf("GetSchemaByIdContext-%d-%d", domainId, id), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), schemaLoadTimeout)
		defer cancel()

		updatedAt, err := f.Store.Schema().GetUpdatedAt(ctx, domainId, id)
		if err != nil {
			return nil, err
		}

		if v, ok := f.schemaCache.Get(id); ok {
			if schema, ok := v.(*model.Schema); ok && schema.UpdatedAt == updatedAt {
				return schema, nil
			}
		}

		schema, err := f.Store.Schema().Get(ctx, domainId, id)
		if err != nil {
			return nil, err
		}

		f.schemaCache.AddWithDefaultExpires(id, schema)

		return schema, nil
	})

	select {
	case <-ctx.Done():
		return nil, model.NewAppError("App", "app.get_schema_by_id.app_err", nil, ctx.Err().Error(), http.StatusInternalServerError)
	case res := <-ch:
		if res.Err != nil {
			if appErr, ok := res.Err.(*model.AppError); ok {
				return nil, appErr
			}

			return nil, model.NewAppError("App", "app.get_schema_by_id.app_err", nil, res.Err.Error(), http.StatusInternalServerError)
		}

		if schema, ok := res.Val.(*model.Schema); ok {
			return schema, nil
		}

		return nil, model.NewAppError("App", "app.get_schema_by_id.app_err", nil, "unexpected schema value", http.StatusInternalServerError)
	}
}

func (f *FlowManager) SearchTransferredRouting(domainId int64, schemaId int) (*model.Routing, *model.AppError) {
	routing, err := f.Store.Schema().GetTransferredRouting(domainId, schemaId)
	if err != nil {
		return nil, err
	}

	routing.Schema, err = f.GetSchema(domainId, routing.SchemaId, routing.SchemaUpdatedAt)
	if err != nil {
		return nil, err
	}

	return routing, nil
}
