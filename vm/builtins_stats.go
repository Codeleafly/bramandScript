package vm

import (
	"math"
	"sort"

	"bramandscript/object"
)

func extractStatsNumbers(args []object.Object) []float64 {
	var nums []float64
	if len(args) == 1 {
		if arr, ok := args[0].(*object.Array); ok {
			arr.Mu.RLock()
			elems := make([]object.Object, len(arr.Elements))
			copy(elems, arr.Elements)
			arr.Mu.RUnlock()
			for _, el := range elems {
				if v, ok := toFloat(el); ok {
					nums = append(nums, v)
				}
			}
		}
	} else {
		for _, arg := range args {
			if v, ok := toFloat(arg); ok {
				nums = append(nums, v)
			}
		}
	}
	return nums
}

func init() {
	RegisterBuiltin("sum", &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			var sum float64
			for _, n := range nums {
				sum += n
			}
			return numberFromFloat(sum)
		},
	})

	meanBuiltin := &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			if len(nums) == 0 {
				return Null
			}
			var sum float64
			for _, n := range nums {
				sum += n
			}
			return &object.Float{Value: sum / float64(len(nums))}
		},
	}
	RegisterBuiltinAliases(meanBuiltin, "mean", "math_mean")

	RegisterBuiltin("median", &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			if len(nums) == 0 {
				return Null
			}
			sort.Float64s(nums)
			n := len(nums)
			if n%2 == 1 {
				return &object.Float{Value: nums[n/2]}
			}
			return &object.Float{Value: (nums[n/2-1] + nums[n/2]) / 2.0}
		},
	})

	RegisterBuiltin("mode", &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			if len(nums) == 0 {
				return Null
			}
			counts := make(map[float64]int)
			maxCount := 0
			var modeVal float64
			for _, n := range nums {
				counts[n]++
				if counts[n] > maxCount {
					maxCount = counts[n]
					modeVal = n
				}
			}
			return numberFromFloat(modeVal)
		},
	})

	RegisterBuiltin("variance", &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			if len(nums) == 0 {
				return Null
			}
			var sum float64
			for _, n := range nums {
				sum += n
			}
			mean := sum / float64(len(nums))
			var sumSq float64
			for _, n := range nums {
				d := n - mean
				sumSq += d * d
			}
			return &object.Float{Value: sumSq / float64(len(nums))}
		},
	})

	RegisterBuiltin("std_dev", &object.Builtin{
		Fn: func(args ...object.Object) object.Object {
			nums := extractStatsNumbers(args)
			if len(nums) == 0 {
				return Null
			}
			var sum float64
			for _, n := range nums {
				sum += n
			}
			mean := sum / float64(len(nums))
			var sumSq float64
			for _, n := range nums {
				d := n - mean
				sumSq += d * d
			}
			return &object.Float{Value: math.Sqrt(sumSq / float64(len(nums)))}
		},
	})
}
