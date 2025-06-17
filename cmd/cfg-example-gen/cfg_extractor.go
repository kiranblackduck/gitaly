package main

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/mitchellh/reflectwalk"
)

// MinimalExtractionTag represents the tag for minimal extraction
const MinimalExtractionTag = "minimal"

type cfgExtractor struct {
	isMapKey   bool
	isMinimal  bool
	containers stack[any]
	keys       stack[string]
	cfg        any
}

// NewCfgExtractor creates a new configuration extractor
func NewCfgExtractor(cfg any, isMinimal bool) *cfgExtractor {
	return &cfgExtractor{
		isMinimal: isMinimal,
		cfg:       cfg,
		containers: stack[any]{
			items: make([]any, 0),
		},
		keys: stack[string]{
			items: make([]string, 0),
		},
	}
}

// Run executes the configuration extraction process and returns the extracted data structure.
func (c *cfgExtractor) Run() (any, error) {
	err := reflectwalk.Walk(c.cfg, c)
	if err != nil {
		return nil, err
	}

	cfgMap, ok := c.containers.pop()
	if !ok {
		return nil, fmt.Errorf("missing output container")
	}

	return cfgMap, nil
}

// Enter is called when we traverse deeper into the struct. If we're entering a
// composite type like a map or slice, we also set up an empty container which is
// later populated when we walk the primitives within the type.
func (c *cfgExtractor) Enter(l reflectwalk.Location) error {
	c.isMapKey = l == reflectwalk.MapKey

	switch l {
	case reflectwalk.Struct, reflectwalk.Map:
		c.containers.push(map[string]any{})
	case reflectwalk.Slice, reflectwalk.Array:
		c.containers.push([]any{})
	}

	return nil
}

// Exit is called when we traverse out of the struct. We need to add the current
// container's values to the parent container as the recursion unwinds.
func (c *cfgExtractor) Exit(l reflectwalk.Location) error {
	// The first value of the stack is the target struct itself
	if c.containers.len() <= 1 {
		return nil
	}

	switch l {
	case reflectwalk.Struct, reflectwalk.Slice, reflectwalk.Array, reflectwalk.Map:
		container, ok := c.containers.pop()
		if !ok {
			return fmt.Errorf("missing container for %s", l)
		}

		parentContainer, ok := c.containers.pop()
		if !ok {
			return fmt.Errorf("missing parent container for %s", l)
		}

		switch ct := parentContainer.(type) {
		case map[string]any:
			key, ok := c.keys.pop()
			if !ok {
				return fmt.Errorf("missing key to store %s in parent map-container", l)
			}

			ct[key] = container
			c.containers.push(ct)
		case []any:
			ct = append(ct, container)
			c.containers.push(ct)
		default:
			return fmt.Errorf("unexpected parent type %T for %s", ct, l)
		}
	}

	return nil
}

// Primitive handles map and slice/array values. The container is popped from the stack
// and v is appropriately placed within it.
func (c *cfgExtractor) Primitive(v reflect.Value) error {
	// Map keys are handled in MapElem
	if c.isMapKey {
		return nil
	}

	var value any
	if v.IsValid() && v.CanInterface() {
		value = v.Interface()
	}

	container, ok := c.containers.pop()
	if !ok {
		return fmt.Errorf("missing container for value %s", value)
	}

	switch ct := container.(type) {
	case map[string]any:
		// The map container can house multiple key/value pairs, so we need to
		// pop the appropriate key. We would've just pushed this key in MapElem().
		key, ok := c.keys.pop()
		if !ok {
			return fmt.Errorf("missing key to store %s in map-container", value)
		}

		ct[key] = value
		c.containers.push(ct)
	case []any:
		// Slices and arrays are simpler. We can just append to the container.
		ct = append(ct, value)
		c.containers.push(ct)
	default:
		return fmt.Errorf("unexpected parent type %T for %s", ct, value)
	}

	return nil
}

func (c *cfgExtractor) StructField(field reflect.StructField, value reflect.Value) error {
	if c.isMinimal {
		exampleTagValue, ok := field.Tag.Lookup("example")
		if !ok {
			return reflectwalk.SkipEntry
		}

		if exampleTagValue != MinimalExtractionTag {
			return fmt.Errorf("example tag must be %q, got %q", MinimalExtractionTag, exampleTagValue)
		}
	}

	// If the `toml` tag was provided, we need to use that as the key name.
	if tagVals, ok := getTagValues(field.Tag, "toml"); ok {
		fname := strings.TrimSpace(tagVals[0])
		c.keys.push(fname)
	} else {
		c.keys.push(field.Name)
	}

	return nil
}

func (c *cfgExtractor) Struct(v reflect.Value) error {
	return nil
}

func (c *cfgExtractor) Map(m reflect.Value) error {
	return nil
}

// MapElem handles each key/value pair within a map. We only use the key here
// as the values are handled in Primitive().
func (c *cfgExtractor) MapElem(_, k, _ reflect.Value) error {
	key, ok := k.Interface().(string)
	if !ok {
		return fmt.Errorf("unsupported map key type %T: only string keys are supported", k.Interface())
	}

	c.keys.push(key)
	return nil
}

func getTagValues(tag reflect.StructTag, key string) ([]string, bool) {
	values, ok := tag.Lookup(key)
	if !ok || strings.TrimSpace(values) == "" {
		return nil, false
	}

	return strings.Split(values, ","), true
}
